package query_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// noLeads is a lead source for tests of an unrestricted scope, which never asks it anything.
var noLeads = &leadsFake{}

type fakeOrderReader struct {
	rows   []query.OrderView
	err    error
	gotTID tenant.ID
	gotLim int
	gotF   query.OrderListFilter
	gotCur pagination.Cursor
}

func (f *fakeOrderReader) ListOrders(_ context.Context, tid tenant.ID, flt query.OrderListFilter, cur pagination.Cursor, limit int) ([]query.OrderView, error) {
	f.gotTID, f.gotF, f.gotCur, f.gotLim = tid, flt, cur, limit
	return f.rows, f.err
}

type fakeQuotationReader struct {
	rows   []query.QuotationView
	err    error
	gotTID tenant.ID
	gotLim int
	gotF   query.QuotationListFilter
}

func (f *fakeQuotationReader) ListQuotations(_ context.Context, tid tenant.ID, flt query.QuotationListFilter, _ pagination.Cursor, limit int) ([]query.QuotationView, error) {
	f.gotTID, f.gotF, f.gotLim = tid, flt, limit
	return f.rows, f.err
}

func orderViews(n int) []query.OrderView {
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	out := make([]query.OrderView, n)
	for i := range out {
		out[i] = query.OrderView{ID: fmt.Sprintf("0190a000-0000-7000-8000-%012d", i), CreatedAt: base.Add(-time.Duration(i) * time.Hour)}
	}
	return out
}

func TestListOrdersPageHandler_PeeksOneExtraRowAndBuildsCursor(t *testing.T) {
	t.Parallel()
	r := &fakeOrderReader{rows: orderViews(3)} // page size 2 -> reader returned 3 (peek)
	h := query.NewListOrdersPageHandler(r, noLeads)
	page, err := h.Handle(t.Context(), query.ListOrdersPageQuery{TenantID: "t1", PageSize: 2, Scope: leadscope.All()})
	require.NoError(t, err)
	require.Equal(t, 3, r.gotLim, "handler asks for page size + 1")
	require.Equal(t, tenant.ID("t1"), r.gotTID)
	require.Len(t, page.Items, 2)
	require.True(t, page.HasMore)
	cur, err := pagination.Decode(page.NextCursor)
	require.NoError(t, err)
	require.Equal(t, "0190a000-0000-7000-8000-000000000001", cur.ID)
}

func TestListOrdersPageHandler_EmptyIsNonNilSlice(t *testing.T) {
	t.Parallel()
	h := query.NewListOrdersPageHandler(&fakeOrderReader{}, noLeads)
	page, err := h.Handle(t.Context(), query.ListOrdersPageQuery{TenantID: "t1", Scope: leadscope.All()})
	require.NoError(t, err)
	require.NotNil(t, page.Items)
	require.False(t, page.HasMore)
}

func TestListOrdersPageHandler_DefaultPageSizeClamped(t *testing.T) {
	t.Parallel()
	r := &fakeOrderReader{}
	_, err := query.NewListOrdersPageHandler(r, noLeads).Handle(t.Context(), query.ListOrdersPageQuery{TenantID: "t1", PageSize: 9999, Scope: leadscope.All()})
	require.NoError(t, err)
	require.Equal(t, pagination.MaxPageSize+1, r.gotLim)
}

func TestListOrdersPageHandler_RequiresTenant(t *testing.T) {
	t.Parallel()
	_, err := query.NewListOrdersPageHandler(&fakeOrderReader{}, noLeads).Handle(t.Context(), query.ListOrdersPageQuery{Scope: leadscope.All()})
	require.Error(t, err)
}

func TestListOrdersPageHandler_ReaderErrorWrapped(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	_, err := query.NewListOrdersPageHandler(&fakeOrderReader{err: boom}, noLeads).Handle(t.Context(), query.ListOrdersPageQuery{TenantID: "t1", Scope: leadscope.All()})
	require.ErrorIs(t, err, boom)
}

func TestListOrdersPageHandler_PassesFilter(t *testing.T) {
	t.Parallel()
	r := &fakeOrderReader{}
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	f := query.OrderListFilter{State: "packed", CustomerLeadID: "lead-1", PlacedFrom: &from}
	_, err := query.NewListOrdersPageHandler(r, noLeads).Handle(t.Context(), query.ListOrdersPageQuery{TenantID: "t1", Filter: f, Scope: leadscope.All()})
	require.NoError(t, err)
	require.Equal(t, f, r.gotF)
}

func TestListQuotationsPageHandler_PeeksAndFilters(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	r := &fakeQuotationReader{rows: []query.QuotationView{
		{ID: "q-0", CreatedAt: base}, {ID: "q-1", CreatedAt: base.Add(-time.Hour)},
	}}
	page, err := query.NewListQuotationsPageHandler(r, noLeads).Handle(t.Context(), query.ListQuotationsPageQuery{
		TenantID: "t1", PageSize: 1, Filter: query.QuotationListFilter{State: "draft"}, Scope: leadscope.All(),
	})
	require.NoError(t, err)
	require.Equal(t, 2, r.gotLim)
	require.Equal(t, "draft", r.gotF.State)
	require.Len(t, page.Items, 1)
	require.True(t, page.HasMore)
}

func TestListQuotationsPageHandler_RequiresTenant(t *testing.T) {
	t.Parallel()
	_, err := query.NewListQuotationsPageHandler(&fakeQuotationReader{}, noLeads).Handle(t.Context(), query.ListQuotationsPageQuery{Scope: leadscope.All()})
	require.Error(t, err)
}
