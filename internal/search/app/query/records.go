package query

import (
	"context"
	"slices"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

const (
	// groupTimeout bounds one module's search, so a slow module never holds the answer.
	groupTimeout = 200 * time.Millisecond
	// parallelGroups bounds the database connections one search takes.
	parallelGroups = 4
)

// Hit is one record found. ParentID names the record that opens it where the record has no page of its
// own (an invoice's order, a batch's product).
type Hit struct {
	ID       string
	Title    string
	Subtitle string
	ParentID string
}

// Group is one module's search: what it answers, what a caller needs to hold to see it, and the search.
type Group struct {
	Kind string
	// Shapes are the searches the group can answer; others do not ask it.
	Shapes Shape
	// Permissions gate the group: holding any one of them is enough.
	Permissions []string
	// Search answers at most limit hits of the company, within the caller's lead scope.
	Search func(ctx context.Context, tenantID tenancy.ID, shape Shape, q string, limit int) ([]Hit, error)
}

// RecordsQuery is the input of GET /search/records. Q is trimmed and length-checked by the port.
type RecordsQuery struct {
	TenantID tenancy.ID
	Q        string
	Limit    int
	// Holds reports whether the caller holds a permission.
	Holds func(permission string) bool
}

// GroupHits is one kind's hits.
type GroupHits struct {
	Kind string
	Hits []Hit
}

// Records is the answer. Partial says a group was left out because it failed or was too slow.
type Records struct {
	Groups  []GroupHits
	Partial bool
}

// RecordsHandler searches every group the caller may see.
type RecordsHandler struct {
	groups  []Group
	timeout time.Duration
	// failed hears why a group was left out.
	failed func(ctx context.Context, kind string, err error)
}

// NewRecordsHandler wires the handler; groups are answered in the order given.
func NewRecordsHandler(groups []Group, failed func(ctx context.Context, kind string, err error)) RecordsHandler {
	return RecordsHandler{groups: groups, timeout: groupTimeout, failed: failed}
}

// Handle asks every permitted group that answers the search's shape. It never fails as a whole: a
// group that fails is left out and the answer says so.
func (h RecordsHandler) Handle(ctx context.Context, q RecordsQuery) (Records, error) {
	shape := classify(q.Q)
	hits := make([][]Hit, len(h.groups))
	errs := make([]error, len(h.groups))
	var g errgroup.Group
	g.SetLimit(parallelGroups)
	for i, group := range h.groups {
		if !shape.Has(group.Shapes) || !slices.ContainsFunc(group.Permissions, q.Holds) {
			continue
		}
		g.Go(func() error {
			gctx, cancel := context.WithTimeout(ctx, h.timeout)
			defer cancel()
			hits[i], errs[i] = group.Search(gctx, q.TenantID, shape, q.Q, q.Limit)
			return nil // one group's failure never cancels the others
		})
	}
	_ = g.Wait()
	out := Records{Groups: []GroupHits{}}
	for i, group := range h.groups {
		switch {
		case errs[i] != nil:
			out.Partial = true
			h.failed(ctx, group.Kind, errs[i])
		case len(hits[i]) > 0:
			out.Groups = append(out.Groups, GroupHits{Kind: group.Kind, Hits: hits[i][:min(len(hits[i]), q.Limit)]})
		}
	}
	return out, nil
}
