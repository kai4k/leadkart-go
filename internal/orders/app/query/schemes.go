package query

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/scheme"
)

// SchemeReadModel reads schemes for display.
type SchemeReadModel interface {
	// GetByID returns the scheme with its customers, or [scheme.ErrNotFound].
	GetByID(ctx context.Context, tenantID tenancy.ID, id scheme.ID) (*scheme.Scheme, error)
	// ListSchemes returns one page, newest first after the cursor, without the customer lists.
	ListSchemes(ctx context.Context, tenantID tenancy.ID, filter SchemeFilter, after pagination.Cursor, limit int) ([]SchemeSummary, error)
	// ListApplicableSchemes returns the running schemes of the products on the day that the customer
	// gets, by product: the customer's own first, then the most generous.
	ListApplicableSchemes(ctx context.Context, tenantID tenancy.ID, customerLeadID string, productIDs []string, on time.Time) ([]*scheme.Scheme, error)
}

// SchemeFilter narrows the list. Status is a display status; Search a name prefix.
type SchemeFilter struct {
	Status     string
	ProductID  string
	CustomerID string
	Search     string
	Today      time.Time
}

// SchemeSummary is one row of the list.
type SchemeSummary struct {
	Scheme        *scheme.Scheme
	CustomerCount int
	DisplayStatus string
}

// businessDay is today where the company is.
func businessDay(ctx context.Context, policy PolicyReader, tid tenancy.ID, now time.Time) (time.Time, bool, error) {
	p, err := policy.ReadPolicy(ctx, tid)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read policy: %w", err)
	}
	// policy-reads: pricing.scheme_enabled
	return expiry.BusinessDay(now, p.Policy.Expiry.BusinessDayUTCOffsetMinutes), p.Policy.Pricing.SchemeEnabled, nil
}

// ListSchemesQuery asks for one page of schemes. A customer filter on a lead the scope does not see
// finds nothing.
type ListSchemesQuery struct {
	TenantID tenancy.ID
	Scope    leadscope.Scope
	Filter   SchemeFilter
	After    pagination.Cursor
	PageSize int
}

// ListSchemesHandler lists schemes.
type ListSchemesHandler struct {
	reader SchemeReadModel
	leads  LeadSource
	policy PolicyReader
	now    func() time.Time
}

// NewListSchemesHandler wires the handler.
func NewListSchemesHandler(reader SchemeReadModel, leads LeadSource, policy PolicyReader, now func() time.Time) ListSchemesHandler {
	if reader == nil || leads == nil || policy == nil || now == nil {
		panic("query: NewListSchemesHandler reader, leads, policy and clock required")
	}
	return ListSchemesHandler{reader: reader, leads: leads, policy: policy, now: now}
}

// Handle returns the page.
func (h ListSchemesHandler) Handle(ctx context.Context, q ListSchemesQuery) (pagination.Page[SchemeSummary], error) {
	var none pagination.Page[SchemeSummary]
	size := pagination.ClampPageSize(q.PageSize)
	var rows []SchemeSummary
	visible := true
	if q.Filter.CustomerID != "" {
		var err error
		if visible, err = leadVisible(ctx, q.Scope, h.leads, q.TenantID, q.Filter.CustomerID); err != nil {
			return none, err
		}
	}
	if visible {
		today, _, err := businessDay(ctx, h.policy, q.TenantID, h.now())
		if err != nil {
			return none, err
		}
		q.Filter.Today = today
		if rows, err = h.reader.ListSchemes(ctx, q.TenantID, q.Filter, q.After, size+1); err != nil {
			return none, fmt.Errorf("list schemes: %w", err)
		}
		for i := range rows {
			rows[i].DisplayStatus = rows[i].Scheme.DisplayStatus(today)
		}
	}
	return pagination.BuildPage(rows, size, pagination.BindTenant(pagination.ListOrdersSchemes, q.TenantID.String()), func(s SchemeSummary) pagination.Cursor {
		return pagination.Cursor{SortValue: s.Scheme.CreatedAt(), ID: string(s.Scheme.ID())}
	})
}

// SchemeCustomer is a named customer of a scheme.
type SchemeCustomer struct {
	LeadID string
	Name   string
}

// SchemeView is one scheme as the caller may see it.
type SchemeView struct {
	Scheme        *scheme.Scheme
	DisplayStatus string
	Customers     []SchemeCustomer
	// Hidden are the scheme's customers outside the caller's scope: counted for the caller, never
	// shown, and kept when they edit the list.
	Hidden []string
}

// GetSchemeQuery asks for one scheme.
type GetSchemeQuery struct {
	TenantID tenancy.ID
	Scope    leadscope.Scope
	ID       scheme.ID
}

// GetSchemeHandler reads one scheme.
type GetSchemeHandler struct {
	reader    SchemeReadModel
	leads     LeadSource
	directory LeadDirectory
	policy    PolicyReader
	now       func() time.Time
}

// NewGetSchemeHandler wires the handler.
func NewGetSchemeHandler(reader SchemeReadModel, leads LeadSource, directory LeadDirectory, policy PolicyReader, now func() time.Time) GetSchemeHandler {
	if reader == nil || leads == nil || directory == nil || policy == nil || now == nil {
		panic("query: NewGetSchemeHandler reader, leads, directory, policy and clock required")
	}
	return GetSchemeHandler{reader: reader, leads: leads, directory: directory, policy: policy, now: now}
}

// Handle returns the scheme, or [scheme.ErrNotFound].
func (h GetSchemeHandler) Handle(ctx context.Context, q GetSchemeQuery) (SchemeView, error) {
	s, err := h.reader.GetByID(ctx, q.TenantID, q.ID)
	if err != nil {
		return SchemeView{}, fmt.Errorf("get scheme: %w", err)
	}
	today, _, err := businessDay(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return SchemeView{}, err
	}
	view := SchemeView{Scheme: s, DisplayStatus: s.DisplayStatus(today)}
	visible, hidden, err := splitByScope(ctx, h.leads, q.TenantID, q.Scope, s.Terms().CustomerIDs)
	view.Hidden = hidden
	if err != nil || len(visible) == 0 {
		return view, err
	}
	contacts, err := h.directory.Contacts(ctx, q.TenantID, visible)
	if err != nil {
		return SchemeView{}, fmt.Errorf("get scheme: customer names: %w", err)
	}
	for _, c := range visible {
		view.Customers = append(view.Customers, SchemeCustomer{LeadID: c, Name: contacts[c].Name})
	}
	return view, nil
}

// splitByScope divides lead ids into those the scope sees and those it does not.
func splitByScope(ctx context.Context, leads LeadSource, tid tenancy.ID, scope leadscope.Scope, ids []string) (visible, hidden []string, err error) {
	inScope, restricted, err := leadIDsInScope(ctx, scope, leads, tid)
	if err != nil || !restricted {
		return ids, nil, err
	}
	seen := make(map[string]bool, len(inScope))
	for _, id := range inScope {
		seen[id] = true
	}
	for _, id := range ids {
		if seen[id] {
			visible = append(visible, id)
		} else {
			hidden = append(hidden, id)
		}
	}
	return visible, hidden, nil
}

// UnknownSchemeCustomersQuery asks which of the lead ids the caller may not name.
type UnknownSchemeCustomersQuery struct {
	TenantID tenancy.ID
	Scope    leadscope.Scope
	LeadIDs  []string
}

// UnknownSchemeCustomersHandler checks the customers a scheme is to name.
type UnknownSchemeCustomersHandler struct {
	leads     LeadSource
	directory LeadDirectory
}

// NewUnknownSchemeCustomersHandler wires the handler.
func NewUnknownSchemeCustomersHandler(leads LeadSource, directory LeadDirectory) UnknownSchemeCustomersHandler {
	if leads == nil || directory == nil {
		panic("query: NewUnknownSchemeCustomersHandler leads and directory required")
	}
	return UnknownSchemeCustomersHandler{leads: leads, directory: directory}
}

// Handle returns those unknown in the company or outside the caller's scope.
func (h UnknownSchemeCustomersHandler) Handle(ctx context.Context, q UnknownSchemeCustomersQuery) ([]string, error) {
	if len(q.LeadIDs) == 0 {
		return nil, nil
	}
	visible, hidden, err := splitByScope(ctx, h.leads, q.TenantID, q.Scope, q.LeadIDs)
	if err != nil {
		return nil, err
	}
	contacts, err := h.directory.Contacts(ctx, q.TenantID, visible)
	if err != nil {
		return nil, fmt.Errorf("scheme customers: %w", err)
	}
	for _, id := range visible {
		if _, ok := contacts[id]; !ok {
			hidden = append(hidden, id)
		}
	}
	return slices.Sorted(slices.Values(hidden)), nil
}

// ApplicableSchemesQuery asks what each product offers the customer on the day (zero: today).
type ApplicableSchemesQuery struct {
	TenantID       tenancy.ID
	Scope          leadscope.Scope
	CustomerLeadID string
	ProductIDs     []string
	On             time.Time
}

// ApplicableSchemesHandler finds the schemes a quotation may pick.
type ApplicableSchemesHandler struct {
	reader SchemeReadModel
	leads  LeadSource
	policy PolicyReader
	now    func() time.Time
}

// NewApplicableSchemesHandler wires the handler.
func NewApplicableSchemesHandler(reader SchemeReadModel, leads LeadSource, policy PolicyReader, now func() time.Time) ApplicableSchemesHandler {
	if reader == nil || leads == nil || policy == nil || now == nil {
		panic("query: NewApplicableSchemesHandler reader, leads, policy and clock required")
	}
	return ApplicableSchemesHandler{reader: reader, leads: leads, policy: policy, now: now}
}

// Handle returns the schemes by product. Nothing when the company has schemes switched off or the
// customer is outside the caller's scope.
func (h ApplicableSchemesHandler) Handle(ctx context.Context, q ApplicableSchemesQuery) (map[string][]*scheme.Scheme, error) {
	today, enabled, err := businessDay(ctx, h.policy, q.TenantID, h.now())
	if err != nil || !enabled {
		return nil, err
	}
	visible, err := leadVisible(ctx, q.Scope, h.leads, q.TenantID, q.CustomerLeadID)
	if err != nil || !visible {
		return nil, err
	}
	if q.On.IsZero() {
		q.On = today
	}
	found, err := h.reader.ListApplicableSchemes(ctx, q.TenantID, q.CustomerLeadID, q.ProductIDs, q.On)
	if err != nil {
		return nil, fmt.Errorf("applicable schemes: %w", err)
	}
	out := map[string][]*scheme.Scheme{}
	for _, s := range found {
		p := s.Terms().ProductID
		out[p] = append(out[p], s)
	}
	return out, nil
}
