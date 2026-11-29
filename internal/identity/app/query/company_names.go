package query

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CompanyRef is a company as a platform row names it (RW3-1).
type CompanyRef struct {
	ID          tenant.ID
	Slug        string
	DisplayName string
}

// CompanyNamer is the consumer-side port that names the companies a page of platform rows
// points at, one batched read per page. Any status resolves.
type CompanyNamer interface {
	Companies(ctx context.Context, ids []tenant.ID) ([]CompanyRef, error)
}

// WithCompanies makes a platform read name the company on each of its rows.
func WithCompanies(d CompanyNamer) AuditOption { return func(w *auditWiring) { w.companies = d } }

// companiesByID names the distinct companies of ids with one lookup; nil directory or no ids is no lookup.
func companiesByID(ctx context.Context, d CompanyNamer, ids []tenant.ID) (map[tenant.ID]CompanyRef, error) {
	none := map[tenant.ID]CompanyRef{}
	if d == nil {
		return none, nil
	}
	seen := make(map[tenant.ID]struct{}, len(ids))
	distinct := make([]tenant.ID, 0, len(ids))
	for _, id := range ids {
		if id.IsZero() {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		distinct = append(distinct, id)
	}
	if len(distinct) == 0 {
		return none, nil
	}
	refs, err := d.Companies(ctx, distinct)
	if err != nil {
		return nil, fmt.Errorf("name companies: %w", err)
	}
	out := make(map[tenant.ID]CompanyRef, len(refs))
	for _, r := range refs {
		out[r.ID] = r
	}
	return out, nil
}
