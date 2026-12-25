package query

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

type registerFake struct {
	invoices, notes []SalesRegisterRow
	reads           int
}

func (f *registerFake) after(rows []SalesRegisterRow, after RegisterAfter, limit int) []SalesRegisterRow {
	f.reads++
	var out []SalesRegisterRow
	for _, r := range rows {
		if len(out) < limit && compareRegisterRows(r, SalesRegisterRow{IssuedAt: after.At, ID: after.ID.String()}) > 0 {
			out = append(out, r)
		}
	}
	return out
}

func (f *registerFake) SalesRegisterInvoices(_ context.Context, _ tenancy.ID, _ SalesRegisterFilter, after RegisterAfter, limit int) ([]SalesRegisterRow, error) {
	return f.after(f.invoices, after, limit), nil
}

func (f *registerFake) SalesRegisterNotes(_ context.Context, _ tenancy.ID, _ SalesRegisterFilter, after RegisterAfter, limit int) ([]SalesRegisterRow, error) {
	return f.after(f.notes, after, limit), nil
}

func (f *registerFake) CountSalesRegister(context.Context, tenancy.ID, SalesRegisterFilter, bool, bool, int) (int, error) {
	f.reads++
	return len(f.invoices) + len(f.notes), nil
}

type registerNames struct{}

func (registerNames) MemberNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return map[string]string{"m1": "Asha"}, nil
}

func registerRow(kind string, n byte, at time.Time) SalesRegisterRow {
	return SalesRegisterRow{Kind: kind, ID: uuid.UUID{15: n}.String(), IssuedAt: at, SellerID: "m1"}
}

func TestSalesRegister_TheDayIsTheIndianBusinessDay(t *testing.T) {
	t.Parallel()
	day, perr := reportperiod.Parse("2026-04-01", "2026-04-01")
	require.Nil(t, perr)
	start, end := day.Instants(330)
	require.Equal(t, time.Date(2026, 3, 31, 18, 30, 0, 0, time.UTC), start.UTC())
	// 23:45 UTC on 31 March is already 1 April in India.
	f := &registerFake{invoices: []SalesRegisterRow{registerRow(RegisterInvoice, 1, time.Date(2026, 3, 31, 23, 45, 0, 0, time.UTC))}}
	page, err := NewSalesRegisterHandler(f, scopedLeadsFake{}, registerNames{}).Handle(t.Context(), SalesRegisterQuery{
		Limit: 10, Scope: leadscope.All(), Period: ReportPeriod{Period: day, Start: start, End: end, OffsetMinutes: 330},
	})
	require.NoError(t, err)
	rows := page.Items
	require.Equal(t, "2026-04-01", rows[0].Day.Format(time.DateOnly))
	require.Equal(t, "Asha", rows[0].SellerName)
}

func TestSalesRegister_MergesBothSourcesInOrderAcrossPages(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)
	f := &registerFake{
		invoices: []SalesRegisterRow{registerRow(RegisterInvoice, 1, at), registerRow(RegisterInvoice, 4, at.Add(2*time.Hour))},
		notes:    []SalesRegisterRow{registerRow(RegisterCreditNote, 2, at), registerRow(RegisterCancellationNote, 3, at.Add(time.Hour))},
	}
	h := NewSalesRegisterHandler(f, scopedLeadsFake{}, registerNames{})
	q := SalesRegisterQuery{Scope: leadscope.All(), Period: ReportPeriod{Start: at.Add(-time.Hour)}}
	var got []byte
	q.Limit = 3
	for more := true; more; {
		page, err := h.Handle(t.Context(), q)
		require.NoError(t, err)
		for _, r := range page.Items {
			id := uuid.MustParse(r.ID)
			got, q.After = append(got, id[15]), RegisterAfter{At: r.IssuedAt, ID: id}
		}
		more = page.HasMore
	}
	require.Equal(t, []byte{1, 2, 3, 4}, got)

	q.Kind, q.After, q.Limit = RegisterCreditNote, RegisterAfter{}, 10
	page, err := h.Handle(t.Context(), q)
	require.NoError(t, err)
	require.Len(t, page.Items, 2, "credit_note includes cancellation notes")
}

type scopedLeadsFake struct {
	LeadSource
	ids []string
}

func (s scopedLeadsFake) LeadIDsAssignedTo(context.Context, tenancy.ID, []string) ([]string, error) {
	return s.ids, nil
}

func TestSalesRegister_ScopeNarrowsToTheLeadsInScope(t *testing.T) {
	t.Parallel()
	me := uuid.NewString()
	own := leadscope.Resolve(leadscope.Input{MembershipID: me}, nil)
	f := &registerFake{}

	page, err := NewSalesRegisterHandler(f, scopedLeadsFake{}, registerNames{}).Handle(t.Context(), SalesRegisterQuery{Scope: own, Limit: 10})
	require.NoError(t, err)
	require.Empty(t, page.Items)
	require.Zero(t, f.reads, "a scope with no leads reads no source")

	h := NewSalesRegisterHandler(f, scopedLeadsFake{ids: []string{"lead-1"}}, registerNames{})
	filter, empty, err := h.filter(t.Context(), SalesRegisterQuery{Scope: own, SellerID: me})
	require.NoError(t, err)
	require.False(t, empty)
	require.True(t, filter.RestrictLeads)
	require.Equal(t, []string{"lead-1"}, filter.LeadIDs)

	_, err = h.Count(t.Context(), SalesRegisterQuery{Scope: own, SellerID: uuid.NewString()}, 10)
	require.ErrorIs(t, err, ErrSellerOutOfReach)
}
