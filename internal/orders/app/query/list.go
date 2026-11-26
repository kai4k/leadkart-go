package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// OrderListFilter narrows the order list. Every field is off at its zero value.
type OrderListFilter struct {
	// State is an exact order state ("" = every state). The port validates it.
	State string
	// CustomerLeadID is the canonical id of the customer lead ("" = every customer).
	CustomerLeadID string
	// PlacedFrom / PlacedTo bound created_at (the order's placed instant):
	// created_at >= PlacedFrom and created_at < PlacedTo. Nil = unbounded.
	PlacedFrom *time.Time
	PlacedTo   *time.Time
	// RestrictToLeads limits the list to orders whose customer lead is in LeadIDs
	// (possibly none). The handler sets it from the caller's lead scope (ADR 0075);
	// the port never does.
	RestrictToLeads bool
	LeadIDs         []string
}

// QuotationListFilter narrows the quotation list; same semantics as [OrderListFilter].
type QuotationListFilter struct {
	State           string
	CustomerLeadID  string
	PlacedFrom      *time.Time
	PlacedTo        *time.Time
	RestrictToLeads bool
	LeadIDs         []string
}

// OrderReader is the read side of the order list, declared with its consumer;
// the implementation lives in orders/adapters. Rows come ordered
// (created_at DESC, id DESC) per ADR 0038, after cursor, at most limit.
type OrderReader interface {
	ListOrders(ctx context.Context, tenantID tenant.ID, filter OrderListFilter, cursor pagination.Cursor, limit int) ([]OrderView, error)
}

// QuotationReader is the read side of the quotation list.
type QuotationReader interface {
	ListQuotations(ctx context.Context, tenantID tenant.ID, filter QuotationListFilter, cursor pagination.Cursor, limit int) ([]QuotationView, error)
}

// ListOrdersPageQuery is the cursor-paginated order list under tenant scope.
type ListOrdersPageQuery struct {
	TenantID tenant.ID
	Cursor   pagination.Cursor
	PageSize int
	Filter   OrderListFilter
	// Scope is the caller's lead scope (ADR 0075); the zero Scope sees nothing.
	Scope leadscope.Scope
}

// ListOrdersPageHandler returns a keyset-paginated page of orders.
type ListOrdersPageHandler struct {
	orders OrderReader
	leads  leadscope.LeadSource
}

// NewListOrdersPageHandler wires the handler. leads answers which leads belong to a scope.
func NewListOrdersPageHandler(orders OrderReader, leads leadscope.LeadSource) ListOrdersPageHandler {
	if orders == nil {
		panic("query: NewListOrdersPageHandler orders required")
	}
	if leads == nil {
		panic("query: NewListOrdersPageHandler leads required")
	}
	return ListOrdersPageHandler{orders: orders, leads: leads}
}

// Handle asks the reader for one row more than the page holds;
// pagination.BuildPage turns the extra row into HasMore + next_cursor. A scope
// that sees no lead at all answers an empty page without reading.
func (h ListOrdersPageHandler) Handle(ctx context.Context, q ListOrdersPageQuery) (pagination.Page[OrderView], error) {
	if q.TenantID.IsZero() {
		return pagination.Page[OrderView]{}, errors.New("orders list_orders: tenant id required")
	}
	leadIDs, restricted, err := q.Scope.LeadFilter(ctx, h.leads, tenancy.ID(q.TenantID))
	if err != nil {
		return pagination.Page[OrderView]{}, fmt.Errorf("orders list_orders: %w", err)
	}
	if restricted && len(leadIDs) == 0 {
		return pagination.Page[OrderView]{Items: []OrderView{}}, nil
	}
	q.Filter.RestrictToLeads, q.Filter.LeadIDs = restricted, leadIDs
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.orders.ListOrders(ctx, q.TenantID, q.Filter, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[OrderView]{}, fmt.Errorf("orders list_orders: %w", err)
	}
	page := pagination.BuildPage(rows, size, func(v OrderView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.CreatedAt, ID: v.ID}
	})
	if page.Items == nil {
		page.Items = []OrderView{}
	}
	return page, nil
}

// ListQuotationsPageQuery is the cursor-paginated quotation list under tenant scope.
type ListQuotationsPageQuery struct {
	TenantID tenant.ID
	Cursor   pagination.Cursor
	PageSize int
	Filter   QuotationListFilter
	Scope    leadscope.Scope
}

// ListQuotationsPageHandler returns a keyset-paginated page of quotations.
type ListQuotationsPageHandler struct {
	quotations QuotationReader
	leads      leadscope.LeadSource
}

// NewListQuotationsPageHandler wires the handler.
func NewListQuotationsPageHandler(quotations QuotationReader, leads leadscope.LeadSource) ListQuotationsPageHandler {
	if quotations == nil {
		panic("query: NewListQuotationsPageHandler quotations required")
	}
	if leads == nil {
		panic("query: NewListQuotationsPageHandler leads required")
	}
	return ListQuotationsPageHandler{quotations: quotations, leads: leads}
}

// Handle mirrors [ListOrdersPageHandler.Handle].
func (h ListQuotationsPageHandler) Handle(ctx context.Context, q ListQuotationsPageQuery) (pagination.Page[QuotationView], error) {
	if q.TenantID.IsZero() {
		return pagination.Page[QuotationView]{}, errors.New("orders list_quotations: tenant id required")
	}
	leadIDs, restricted, err := q.Scope.LeadFilter(ctx, h.leads, tenancy.ID(q.TenantID))
	if err != nil {
		return pagination.Page[QuotationView]{}, fmt.Errorf("orders list_quotations: %w", err)
	}
	if restricted && len(leadIDs) == 0 {
		return pagination.Page[QuotationView]{Items: []QuotationView{}}, nil
	}
	q.Filter.RestrictToLeads, q.Filter.LeadIDs = restricted, leadIDs
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.quotations.ListQuotations(ctx, q.TenantID, q.Filter, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[QuotationView]{}, fmt.Errorf("orders list_quotations: %w", err)
	}
	page := pagination.BuildPage(rows, size, func(v QuotationView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.CreatedAt, ID: v.ID}
	})
	if page.Items == nil {
		page.Items = []QuotationView{}
	}
	return page, nil
}
