package query

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
)

// SavedViewsQuery asks for the views Viewer may open a list with.
type SavedViewsQuery struct {
	TenantID tenancy.ID
	Viewer   memberid.ID
	ListKey  string
}

// SavedViewItem is one view as its reader sees it.
type SavedViewItem struct {
	ID         savedview.ID
	Name       string
	Visibility savedview.Visibility
	Mine       bool
	IsDefault  bool
	Payload    []byte
	Alerts     bool
	Owner      memberid.ID
	UpdatedAt  time.Time
}

// SavedViewReader reads the views a member may open a list with.
type SavedViewReader interface {
	// ListVisible answers the live views of a list that owner saved and the team views the
	// managers saved, unordered.
	ListVisible(ctx context.Context, tenantID tenancy.ID, owner memberid.ID, managers []memberid.ID, listKey string) ([]*savedview.View, error)
}

// SavedViewDefaultReader reads which view a member opens a list with.
type SavedViewDefaultReader interface {
	// GetByList answers the choice, or [savedview.ErrNotFound] when the member never made one.
	GetByList(ctx context.Context, tenantID tenancy.ID, owner memberid.ID, listKey string) (*savedview.Default, error)
}

// SavedViewsHandler answers the viewer's own views and their managers' team views.
type SavedViewsHandler struct {
	views    SavedViewReader
	defaults SavedViewDefaultReader
	chain    AncestorReader
	lists    func() (savedview.Lists, error)
}

// NewSavedViewsHandler wires the handler.
func NewSavedViewsHandler(
	views SavedViewReader, defaults SavedViewDefaultReader, chain AncestorReader,
	lists func() (savedview.Lists, error),
) SavedViewsHandler {
	if views == nil || defaults == nil || chain == nil || lists == nil {
		panic("query: NewSavedViewsHandler: every dependency is required")
	}
	return SavedViewsHandler{views: views, defaults: defaults, chain: chain, lists: lists}
}

// Handle answers the views by name. A viewer with no membership of the company (an operator
// reading it) has none.
func (h SavedViewsHandler) Handle(ctx context.Context, q SavedViewsQuery) ([]SavedViewItem, error) {
	lists, err := h.lists()
	if err != nil {
		return nil, err
	}
	if _, ok := lists[q.ListKey]; !ok {
		return nil, savedview.ErrUnknownList
	}
	if q.Viewer.IsZero() {
		return []SavedViewItem{}, nil
	}
	nodes, err := h.chain.Ancestors(ctx, tenancy.ID(q.TenantID.String()), q.Viewer.String())
	if err != nil {
		return nil, fmt.Errorf("saved views: managers: %w", err)
	}
	managers := make([]memberid.ID, len(nodes))
	for i, n := range nodes {
		managers[i] = memberid.ID(n.ID)
	}
	views, err := h.views.ListVisible(ctx, q.TenantID, q.Viewer, managers, q.ListKey)
	if err != nil {
		return nil, fmt.Errorf("saved views: %w", err)
	}
	var chosen savedview.ID
	d, err := h.defaults.GetByList(ctx, q.TenantID, q.Viewer, q.ListKey)
	switch {
	case err == nil:
		chosen = d.ViewID()
	case !errors.Is(err, savedview.ErrNotFound):
		return nil, fmt.Errorf("saved views: default: %w", err)
	}
	items := make([]SavedViewItem, 0, len(views))
	for _, v := range views {
		items = append(items, SavedViewItem{
			ID: v.ID(), Name: v.Name(), Visibility: v.Visibility(), Mine: v.Owner() == q.Viewer,
			IsDefault: v.ID() == chosen, Payload: v.Payload(), Alerts: v.Alerts(), Owner: v.Owner(), UpdatedAt: v.UpdatedAt(),
		})
	}
	slices.SortFunc(items, func(a, b SavedViewItem) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.ID.String(), b.ID.String()))
	})
	return items, nil
}

// AlertingViewReader reads every company's live views of a list that ask for alerts.
type AlertingViewReader interface {
	ListAlerting(ctx context.Context, listKey string) ([]*savedview.View, error)
}

// AlertingView is one saved view that asks to be told about new matching rows.
type AlertingView struct {
	TenantID tenancy.ID
	Owner    memberid.ID
	Name     string
	Payload  []byte
}

// AlertingViewsHandler answers the new-match alert the views to test.
type AlertingViewsHandler struct{ views AlertingViewReader }

// NewAlertingViewsHandler wires the handler.
func NewAlertingViewsHandler(views AlertingViewReader) AlertingViewsHandler {
	if views == nil {
		panic("query: NewAlertingViewsHandler views required")
	}
	return AlertingViewsHandler{views: views}
}

// Handle answers the alerting views of listKey.
func (h AlertingViewsHandler) Handle(ctx context.Context, listKey string) ([]AlertingView, error) {
	views, err := h.views.ListAlerting(ctx, listKey)
	if err != nil {
		return nil, fmt.Errorf("alerting_views: %w", err)
	}
	out := make([]AlertingView, len(views))
	for i, v := range views {
		out[i] = AlertingView{TenantID: v.TenantID(), Owner: v.Owner(), Name: v.Name(), Payload: v.Payload()}
	}
	return out, nil
}
