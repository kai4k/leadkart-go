package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
)

type fakeChequeReader struct{ got query.ChequeFilter }

// CountCheques satisfies the reader; no test here counts.
func (*fakeChequeReader) CountCheques(context.Context, tenancy.ID, query.ChequeFilter, int) (int, error) {
	return 0, nil
}

func (f *fakeChequeReader) ListCheques(_ context.Context, _ tenancy.ID, flt query.ChequeFilter, _ pagination.Cursor, _ int) ([]*cheque.Cheque, error) {
	f.got = flt
	return nil, nil
}

func (f *fakeChequeReader) OrderRefs(context.Context, tenancy.ID, []string) (map[string]query.OrderRef, error) {
	return map[string]query.OrderRef{}, nil
}

func dateOf(p *time.Time) string {
	if p == nil {
		return ""
	}
	return p.Format(time.DateOnly)
}

// Each list of the register is a state and a date range on the company's business date. A stale cheque
// (more than three months past its date) is not "to deposit": it has its own list, whose action is to hand
// it back (RCV-I7).
func TestListCheques_ViewsAreStatesAndDateRanges(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 4, 30, 6, 0, 0, 0, time.UTC) // 30 Apr in IST: FreshFrom is 30 Jan
	for view, want := range map[string]struct{ state, dueBy, datedAfter string }{
		query.ChequeViewToDeposit:  {"in_hand", "2027-04-30", "2027-01-29"},
		query.ChequeViewStale:      {"in_hand", "2027-01-29", ""},
		query.ChequeViewPostDated:  {"in_hand", "", "2027-04-30"},
		query.ChequeViewInClearing: {"deposited", "", ""},
		query.ChequeViewBounced:    {"bounced", "", ""},
		query.ChequeViewCleared:    {"cleared", "", ""},
		query.ChequeViewReturned:   {"returned", "", ""},
		query.ChequeViewSettled:    {"settled", "", ""},
	} {
		t.Run(view, func(t *testing.T) {
			t.Parallel()
			rows := &fakeChequeReader{}
			h := query.NewListChequesPageHandler(rows, &leadsFake{}, query.WithPolicy(fixedPolicy{offset: 330}), query.WithClock(func() time.Time { return now }))
			_, err := h.Handle(t.Context(), query.ListChequesPageQuery{TenantID: recTenant, View: view, Scope: leadscope.All()})
			require.NoError(t, err)
			require.Equal(t, want.state, rows.got.State)
			require.Equal(t, want.dueBy, dateOf(rows.got.DueBy))
			require.Equal(t, want.datedAfter, dateOf(rows.got.DatedAfter))
			// the history lists show the latest first (RCV-M7); the work lists the oldest first
			history := view == query.ChequeViewCleared || view == query.ChequeViewBounced || view == query.ChequeViewReturned || view == query.ChequeViewSettled
			want := listquery.Sort{Key: query.ChequeSortDate, Dir: listquery.Asc}
			if history {
				want.Dir = listquery.Desc
			}
			require.Equal(t, want, rows.got.Sort)
		})
	}
	require.True(t, query.IsValidChequeView(query.ChequeViewStale))
}
