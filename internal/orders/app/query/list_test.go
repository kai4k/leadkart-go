package query_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// noLeads is a lead source for tests of an unrestricted scope, which never asks it anything.
var noLeads = &leadsFake{}

type fakeOrderReader struct {
	rows   []query.OrderView
	err    error
	gotTID tenancy.ID
	gotLim int
	gotF   query.OrderListFilter
	gotCur pagination.Cursor
}

func (f *fakeOrderReader) ListOrders(_ context.Context, tid tenancy.ID, flt query.OrderListFilter, cur pagination.Cursor, limit int) ([]query.OrderView, error) {
	f.gotTID, f.gotF, f.gotCur, f.gotLim = tid, flt, cur, limit
	return f.rows, f.err
}

type fakeQuotationReader struct {
	rows   []query.QuotationView
	err    error
	gotTID tenancy.ID
	gotLim int
	gotF   query.QuotationListFilter
}

func (f *fakeQuotationReader) ListQuotations(_ context.Context, tid tenancy.ID, flt query.QuotationListFilter, _ pagination.Cursor, limit int) ([]query.QuotationView, error) {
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
	require.Equal(t, tenancy.ID("t1"), r.gotTID)
	require.Len(t, page.Items, 2)
	require.True(t, page.HasMore)
	cur := bindtest.OpensFor(t, page.NextCursor, pagination.BindTenant(pagination.ListOrdersOrders, "t1"), "placed:desc", pagination.ValueTime)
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
	f := query.OrderListFilter{Statuses: []string{"packed"}, CustomerLeadID: "lead-1"} // the placed instants come from Placed
	_, err := query.NewListOrdersPageHandler(r, noLeads).Handle(t.Context(), query.ListOrdersPageQuery{TenantID: "t1", Filter: f, Scope: leadscope.All()})
	require.NoError(t, err)
	require.Equal(t, f, r.gotF)
}

type policyAt struct{ offsetMinutes int }

func (p policyAt) ReadPolicy(context.Context, tenancy.ID) (commercepolicy.Versioned, error) {
	v := commercepolicy.Initial()
	v.Policy.Expiry.BusinessDayUTCOffsetMinutes = p.offsetMinutes
	return v, nil
}

// RW2-3: placed_from / placed_to are calendar days of the company's business day (its UTC offset in the
// commerce policy, +05:30 by default), so "today" in Indore starts at 18:30 UTC the day before, not at
// midnight UTC; placed_to takes the whole of its day.
func TestLists_PlacedDaysAreTheCompanysBusinessDays(t *testing.T) {
	t.Parallel()
	day := func(d int) *time.Time { v := time.Date(2026, 11, d, 0, 0, 0, 0, time.UTC); return &v }
	ist := query.WithPolicy(policyAt{offsetMinutes: 330})
	or := &fakeOrderReader{}
	_, err := query.NewListOrdersPageHandler(or, noLeads, ist).Handle(t.Context(), query.ListOrdersPageQuery{
		TenantID: "t1", Scope: leadscope.All(), Placed: query.PlacedDays{From: day(27), To: day(27)},
	})
	require.NoError(t, err)
	require.Equal(t, time.Date(2026, 11, 26, 18, 30, 0, 0, time.UTC), *or.gotF.PlacedFrom)
	require.Equal(t, time.Date(2026, 11, 27, 18, 30, 0, 0, time.UTC), *or.gotF.PlacedTo)

	qr := &fakeQuotationReader{}
	_, err = query.NewListQuotationsPageHandler(qr, noLeads, query.WithPolicy(policyAt{offsetMinutes: -300})).Handle(t.Context(), query.ListQuotationsPageQuery{
		TenantID: "t1", Scope: leadscope.All(), Placed: query.PlacedDays{From: day(1)},
	})
	require.NoError(t, err)
	require.Equal(t, time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC), *qr.gotF.PlacedFrom, "a zone west of UTC starts its day later")
	require.Nil(t, qr.gotF.PlacedTo)

	_, err = query.NewListOrdersPageHandler(&fakeOrderReader{}, noLeads).Handle(t.Context(), query.ListOrdersPageQuery{
		TenantID: "t1", Scope: leadscope.All(), Placed: query.PlacedDays{From: day(1)},
	})
	require.Error(t, err, "a day filter without the company's policy wired is refused, never read as UTC")
}

func TestListQuotationsPageHandler_PeeksAndFilters(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	r := &fakeQuotationReader{rows: []query.QuotationView{
		{ID: uuid.NewString(), CreatedAt: base}, {ID: uuid.NewString(), CreatedAt: base.Add(-time.Hour)},
	}}
	page, err := query.NewListQuotationsPageHandler(r, noLeads).Handle(t.Context(), query.ListQuotationsPageQuery{
		TenantID: "t1", PageSize: 1, Filter: query.QuotationListFilter{Statuses: []string{"draft"}}, Scope: leadscope.All(),
	})
	require.NoError(t, err)
	require.Equal(t, 2, r.gotLim)
	require.Equal(t, []string{"draft"}, r.gotF.Statuses)
	require.Len(t, page.Items, 1)
	require.True(t, page.HasMore)
	bindtest.OpensFor(t, page.NextCursor, pagination.BindTenant(pagination.ListOrdersQuotations, "t1"), "placed:desc", pagination.ValueTime)
}

func TestListQuotationsPageHandler_RequiresTenant(t *testing.T) {
	t.Parallel()
	_, err := query.NewListQuotationsPageHandler(&fakeQuotationReader{}, noLeads).Handle(t.Context(), query.ListQuotationsPageQuery{Scope: leadscope.All()})
	require.Error(t, err)
}

func (f *fakeOrderReader) CountOrders(context.Context, tenancy.ID, query.OrderListFilter, int) (int, error) {
	return 0, nil
}
