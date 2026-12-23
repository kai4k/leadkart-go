package query

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// TenantStatusCounts is the number of companies per status: the chips of the operator's list.
type TenantStatusCounts struct{ Active, Suspended, Pending int64 }

// ListTenantsPageQuery is the operator's companies list (C3-3): keyset-paginated, optionally of one
// status and/or searched by name.
type ListTenantsPageQuery struct {
	Cursor   pagination.Cursor
	PageSize int
	Status   *tenant.Status // nil = every status
	Query    string         // contains, case-insensitive, over slug, legal and display name; "" = off
}

// TenantsPageView is one page of the list. Counts is set on the first page only: they are one grouped
// read of the whole table, the same whatever the filter is.
type TenantsPageView struct {
	Page   pagination.Page[TenantView]
	Counts *TenantStatusCounts
}

// ListTenantsPageHandler runs the operator's companies list.
type ListTenantsPageHandler struct {
	licensed LicenceReadModel
	now      func() time.Time
	tenants  CompanyPageReadModel
}

// NewListTenantsPageHandler wires the handler.
func NewListTenantsPageHandler(t CompanyPageReadModel, licensed LicenceReadModel, now func() time.Time) ListTenantsPageHandler {
	if t == nil || licensed == nil || now == nil {
		panic("query: NewListTenantsPageHandler tenants, licensed and now required")
	}
	return ListTenantsPageHandler{tenants: t, licensed: licensed, now: now}
}

// Handle returns the page, newest company first, with the platform company at the head of the FIRST page
// when it matches the filters (it rides on top: it does not count toward the page size, so the keyset
// below it is unchanged).
func (h ListTenantsPageHandler) Handle(ctx context.Context, q ListTenantsPageQuery) (TenantsPageView, error) {
	size := pagination.ClampPageSize(q.PageSize)
	first := q.Cursor.ID == "" && q.Cursor.SortValue.IsZero()
	beforeAt, beforeID := q.Cursor.SortValue, q.Cursor.ID
	if first {
		beforeAt, beforeID = pagination.FirstPageSortValue(), pagination.FirstPageID
	}
	rows, err := h.tenants.ListPage(ctx, tenant.PageFilter{Status: q.Status, Query: q.Query}, beforeAt, beforeID, size+1)
	if err != nil {
		return TenantsPageView{}, fmt.Errorf("list_tenants_page: %w", err)
	}
	licensed, err := h.licensedAmong(ctx, rows)
	if err != nil {
		return TenantsPageView{}, err
	}
	views := make([]TenantView, 0, len(rows))
	for _, t := range rows {
		views = append(views, projectTenant(t, licensed[t.ID()]))
	}
	page, err := pagination.BuildPage(views, size, pagination.BindPlatform(pagination.ListIdentityTenants), func(v TenantView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.CreatedAt, ID: v.ID}
	})
	if err != nil {
		return TenantsPageView{}, err
	}
	if page.Items == nil {
		page.Items = []TenantView{}
	}
	out := TenantsPageView{Page: page}
	if !first {
		return out, nil
	}
	if p, ok, err := h.platformTenant(ctx, q); err != nil {
		return TenantsPageView{}, err
	} else if ok {
		out.Page.Items = append([]TenantView{p}, out.Page.Items...)
	}
	counts, err := h.tenants.CountByStatus(ctx)
	if err != nil {
		return TenantsPageView{}, fmt.Errorf("list_tenants_page: counts: %w", err)
	}
	out.Counts = &TenantStatusCounts{Active: counts.Active, Suspended: counts.Suspended, Pending: counts.Pending}
	return out, nil
}

// platformTenant is the platform company when it passes the filters of the query.
func (h ListTenantsPageHandler) platformTenant(ctx context.Context, q ListTenantsPageQuery) (TenantView, bool, error) {
	s, err := slug.New(tenancy.PlatformSlug)
	if err != nil {
		return TenantView{}, false, fmt.Errorf("list_tenants_page: platform slug: %w", err)
	}
	t, err := h.tenants.GetBySlug(ctx, s)
	if errors.Is(err, tenant.ErrNotFound) {
		return TenantView{}, false, nil
	}
	if err != nil {
		return TenantView{}, false, fmt.Errorf("list_tenants_page: platform tenant: %w", err)
	}
	if q.Status != nil && t.Status() != *q.Status {
		return TenantView{}, false, nil
	}
	if q.Query != "" && !strings.Contains(strings.ToLower(t.Slug().String()+" "+t.LegalName()+" "+t.DisplayName()), strings.ToLower(q.Query)) {
		return TenantView{}, false, nil
	}
	licensed, err := h.licensedAmong(ctx, []*tenant.Tenant{t})
	if err != nil {
		return TenantView{}, false, err
	}
	return projectTenant(t, licensed[t.ID()]), true, nil
}

// licensedAmong answers, in one read, which of the companies hold a licence in force today.
func (h ListTenantsPageHandler) licensedAmong(ctx context.Context, rows []*tenant.Tenant) (map[tenancy.ID]bool, error) {
	if len(rows) == 0 {
		return map[tenancy.ID]bool{}, nil
	}
	ids := make([]tenancy.ID, len(rows))
	for i, t := range rows {
		ids[i] = t.ID()
	}
	licensed, err := h.licensed.LicensedCompanies(ctx, ids, companylicence.BusinessDay(h.now()))
	if err != nil {
		return nil, fmt.Errorf("list_tenants_page: licences: %w", err)
	}
	return licensed, nil
}
