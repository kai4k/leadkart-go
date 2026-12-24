package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

type fakeReceivables struct {
	rows       []query.ReceivableView
	gotFilter  query.ReceivableFilter
	gotLimit   int
	listCalled bool
}

func (f *fakeReceivables) ListOpen(_ context.Context, _ tenancy.ID, flt query.ReceivableFilter, _ pagination.Cursor, limit int) ([]query.ReceivableView, error) {
	f.listCalled, f.gotFilter, f.gotLimit = true, flt, limit
	return append([]query.ReceivableView(nil), f.rows...), nil
}

func (f *fakeReceivables) Get(_ context.Context, _ tenancy.ID, id string) (query.ReceivableView, error) {
	for _, r := range f.rows {
		if r.InvoiceID == id {
			return r, nil
		}
	}
	return query.ReceivableView{}, query.ErrReceivableNotFound
}

func (f *fakeReceivables) Reminders(context.Context, tenancy.ID, string) ([]query.ReminderView, error) {
	return nil, nil
}

type fixedPolicy struct{ soon, offset int }

func (p fixedPolicy) ReadPolicy(context.Context, tenancy.ID) (commercepolicy.Versioned, error) {
	v := commercepolicy.Initial()
	v.Policy.Credit.DueSoonDays = p.soon
	v.Policy.Expiry.BusinessDayUTCOffsetMinutes = p.offset
	return v, nil
}

func d(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return t
}

const recTenant = tenancy.ID("0190a000-0000-7000-8000-0000000000ff")

// 2026-12-10 12:00 IST is 06:30 UTC the same day; 2026-12-10 00:10 IST is 2026-12-09 18:40 UTC.
func TestListReceivables_StatusIsDerivedOnTheBusinessDate(t *testing.T) {
	t.Parallel()
	rows := &fakeReceivables{rows: []query.ReceivableView{
		{InvoiceID: "a", DueOn: d("2026-12-09"), OutstandingPaise: 100},
		{InvoiceID: "b", DueOn: d("2026-12-10"), OutstandingPaise: 100},
		{InvoiceID: "c", DueOn: d("2026-12-12"), OutstandingPaise: 100},
		{InvoiceID: "d", DueOn: d("2027-02-01"), OutstandingPaise: 100},
	}}
	// 00:10 IST on the 10th: the business date is the 10th although UTC is still the 9th.
	now := time.Date(2026, 12, 9, 18, 40, 0, 0, time.UTC)
	h := query.NewListReceivablesPageHandler(rows, &leadsFake{}, query.WithPolicy(fixedPolicy{soon: 3, offset: 330}), query.WithClock(func() time.Time { return now }))

	page, err := h.Handle(t.Context(), query.ListReceivablesPageQuery{TenantID: recTenant, Scope: leadscope.All()})
	require.NoError(t, err)
	got := map[string]receivable.Status{}
	for _, v := range page.Items {
		got[v.InvoiceID] = v.Status
	}
	require.Equal(t, map[string]receivable.Status{
		"a": receivable.StatusOverdue, "b": receivable.StatusDueToday, "c": receivable.StatusDueSoon, "d": receivable.StatusNotDue,
	}, got)
	require.Equal(t, 1, page.Items[0].DaysPastDue)
	require.Equal(t, receivable.Bucket1to30, page.Items[0].Bucket)
	require.Equal(t, pagination.ClampPageSize(0)+1, rows.gotLimit, "asks for one row more than the page")
}

func TestListReceivables_StatusFilterBecomesADueRange(t *testing.T) {
	t.Parallel()
	rows := &fakeReceivables{}
	now := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	h := query.NewListReceivablesPageHandler(rows, &leadsFake{}, query.WithPolicy(fixedPolicy{soon: 3}), query.WithClock(func() time.Time { return now }))

	_, err := h.Handle(t.Context(), query.ListReceivablesPageQuery{TenantID: recTenant, Scope: leadscope.All(), Status: receivable.StatusOverdue})
	require.NoError(t, err)
	require.Nil(t, rows.gotFilter.DueFrom)
	require.Equal(t, "2026-12-09", rows.gotFilter.DueTo.Format(time.DateOnly))

	// overdue AND the 1-30 bucket: the range is the intersection, 30 days back to yesterday
	_, err = h.Handle(t.Context(), query.ListReceivablesPageQuery{TenantID: recTenant, Scope: leadscope.All(), Status: receivable.StatusOverdue, Bucket: receivable.Bucket1to30})
	require.NoError(t, err)
	require.Equal(t, "2026-11-10", rows.gotFilter.DueFrom.Format(time.DateOnly))
	require.Equal(t, "2026-12-09", rows.gotFilter.DueTo.Format(time.DateOnly))

	// not_due AND the 90+ bucket can hold no row: no read at all
	rows.listCalled = false
	page, err := h.Handle(t.Context(), query.ListReceivablesPageQuery{TenantID: recTenant, Scope: leadscope.All(), Status: receivable.StatusNotDue, Bucket: receivable.Bucket90Plus})
	require.NoError(t, err)
	require.Empty(t, page.Items)
	require.False(t, rows.listCalled)
}

func TestListReceivables_AScopeThatSeesNoLeadReadsNothing(t *testing.T) {
	t.Parallel()
	rows := &fakeReceivables{rows: []query.ReceivableView{{InvoiceID: "a", DueOn: d("2026-12-09"), OutstandingPaise: 1}}}
	h := query.NewListReceivablesPageHandler(rows, &leadsFake{}, query.WithPolicy(fixedPolicy{}))
	page, err := h.Handle(t.Context(), query.ListReceivablesPageQuery{TenantID: recTenant}) // zero Scope
	require.NoError(t, err)
	require.Empty(t, page.Items)
	require.False(t, rows.listCalled)
}

func TestGetReceivable_OutsideTheScopeIsNotFound(t *testing.T) {
	t.Parallel()
	const lead = "0190a000-0000-7000-8000-0000000000aa"
	rows := &fakeReceivables{rows: []query.ReceivableView{{InvoiceID: "a", CustomerLeadID: lead, DueOn: d("2026-12-09"), OutstandingPaise: 1}}}
	leads := &leadsFake{assignee: map[string]string{lead: scopePeer}}
	h := query.NewGetReceivableHandler(rows, leads, query.WithPolicy(fixedPolicy{}))

	_, err := h.Handle(t.Context(), query.GetReceivableQuery{TenantID: recTenant, InvoiceID: "a", Scope: leadscope.All()})
	require.NoError(t, err)
	_, err = h.Handle(t.Context(), query.GetReceivableQuery{TenantID: recTenant, InvoiceID: "a"})
	require.ErrorIs(t, err, query.ErrReceivableNotFound)
	_, err = h.Handle(t.Context(), query.GetReceivableQuery{TenantID: recTenant, InvoiceID: "zzz", Scope: leadscope.All()})
	require.ErrorIs(t, err, query.ErrReceivableNotFound)
}

// Lane OA round 1: ?missing=bill_number opens the opening bills imported without a number (the rows the
// data-completeness count of opening_receivable counts); any other gap names nothing the list holds.
func TestListReceivables_MissingBillNumberNarrowsToTheGaps(t *testing.T) {
	t.Parallel()
	rows := &fakeReceivables{}
	now := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	h := query.NewListReceivablesPageHandler(rows, &leadsFake{}, query.WithPolicy(fixedPolicy{soon: 3}), query.WithClock(func() time.Time { return now }))

	_, err := h.Handle(t.Context(), query.ListReceivablesPageQuery{TenantID: recTenant, Scope: leadscope.All(), Missing: "bill_number"})
	require.NoError(t, err)
	require.True(t, rows.gotFilter.MissingBillNumber)

	_, err = h.Handle(t.Context(), query.ListReceivablesPageQuery{TenantID: recTenant, Scope: leadscope.All(), Missing: "phone"})
	require.ErrorIs(t, err, query.ErrInvalidMissingFilter)
}

func (f *fakeReceivables) CountOpen(context.Context, tenancy.ID, query.ReceivableFilter, int) (int, error) {
	return 0, nil
}
