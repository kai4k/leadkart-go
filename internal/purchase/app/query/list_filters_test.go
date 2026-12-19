package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// receiptPages, billPages and challanPages record the filter each list read was asked with.
type receiptPages struct {
	query.ReceiptReader
	asked *[]query.ReceiptFilter
}

func (r receiptPages) ListPage(_ context.Context, _ tenant.ID, f query.ReceiptFilter, _ query.Page) (pagination.Page[query.ReceiptRow], error) {
	*r.asked = append(*r.asked, f)
	return pagination.Page[query.ReceiptRow]{}, nil
}

type billPages struct {
	query.BillReader
	asked *[]query.BillFilter
}

func (r billPages) ListPage(_ context.Context, _ tenant.ID, f query.BillFilter, _ query.Page) (pagination.Page[query.BillRow], error) {
	*r.asked = append(*r.asked, f)
	return pagination.Page[query.BillRow]{}, nil
}

type challanPages struct {
	query.JobWorkReader
	asked *[]query.ChallanFilter
}

func (r challanPages) ListPage(_ context.Context, _ tenant.ID, f query.ChallanFilter, _ query.Page) (pagination.Page[query.ChallanRow], error) {
	*r.asked = append(*r.asked, f)
	return pagination.Page[query.ChallanRow]{}, nil
}

func TestListReceipts_StatusFilter(t *testing.T) {
	t.Parallel()
	var asked []query.ReceiptFilter
	h := query.NewListReceiptsHandler(receiptPages{asked: &asked})
	list := func(f query.ReceiptFilter) error {
		_, err := h.Handle(t.Context(), query.ListReceiptsQuery{TenantID: "t", Filter: f})
		return err
	}
	require.ErrorIs(t, list(query.ReceiptFilter{Status: "lost"}), query.ErrInvalidFilter)
	for _, status := range []string{"pending", "failed", "cancelling", "cancelled"} {
		require.NoError(t, list(query.ReceiptFilter{ToBill: true, Status: status}), status)
	}
	require.Empty(t, asked, "only a received receipt is ever to bill: nothing is read")

	require.NoError(t, list(query.ReceiptFilter{ToBill: true, Status: "received"}))
	require.NoError(t, list(query.ReceiptFilter{Status: "cancelled"}))
	require.Equal(t, []query.ReceiptFilter{{ToBill: true}, {Status: "cancelled"}}, asked)
}

func TestListBills_StatusFilter(t *testing.T) {
	t.Parallel()
	var asked []query.BillFilter
	h := query.NewListBillsHandler(billPages{asked: &asked})
	list := func(status string) error {
		_, err := h.Handle(t.Context(), query.ListBillsQuery{TenantID: "t", Status: status})
		return err
	}
	require.ErrorIs(t, list("paid"), query.ErrInvalidFilter)
	require.Empty(t, asked)
	for _, status := range []string{"", "live", "cancelled"} {
		require.NoError(t, list(status), status)
	}
	require.Equal(t, []query.BillFilter{{}, {Status: "live"}, {Status: "cancelled"}}, asked)
}

func TestListChallans_ReturnDue(t *testing.T) {
	t.Parallel()
	var asked []query.ChallanFilter
	h := query.NewListChallansHandler(challanPages{asked: &asked})
	today := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	list := func(returnDue string) error {
		_, err := h.Handle(t.Context(), query.ListChallansQuery{TenantID: "t", ReturnDue: returnDue, Today: today})
		return err
	}
	require.ErrorIs(t, list("late"), query.ErrInvalidFilter)
	require.Empty(t, asked)
	require.NoError(t, list(""))
	require.NoError(t, list("soon"))
	require.NoError(t, list("overdue"))
	lastDue := today.AddDate(0, 0, -365) // sent on this day, the inputs are due back today
	require.Equal(t, []query.ChallanFilter{
		{},
		{OpenOnly: true, SentAfter: lastDue, SentBy: lastDue.AddDate(0, 0, 30)},
		{OpenOnly: true, SentBy: lastDue},
	}, asked)
}
