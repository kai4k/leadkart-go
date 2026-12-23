//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// LF-SB: a typed text is a residual of the receipts walk, never a refusal of its own. A company of 2,000 receipts
// whose numbers all start RCT-, of which a rep's scope holds 3, a typed customer 3, a typed order 2, a status 2, a method 3 and a date
// range 4: each of those reads gets its page (the count and the key reads apply the scope, the customer, the order, the status, the
// method and the dates before their LIMIT), and the company-wide read of the same text fills its page of the walk.
func TestReceiptList_ATextThatStartsManyNumbersIsNoRefusal(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tid := uuid.New()
	scoped, other, order := uuid.New(), uuid.New(), uuid.New()
	owner, q := replicaOwner(t)
	// numbers 1000 to 2999 (RCT-1000 to RCT-2999); receipts 1000, 1001, 1002 are the scoped customer's: 1000 and 1001 are cash, 1002 is
	// upi and cancelled, 1001 is earmarked to the order, 1000 is received on 2026-11-02, the rest of its three and the others on 2026-12-01
	require.NoError(t, q.OrdersIZSeedSearchScopeReceipts(ctx, ownerseed.OrdersIZSeedSearchScopeReceiptsParams{
		TenantID: tid.String(), Scoped: scoped.String(), Other: other.String(), OrderID: order.String()}))
	pgtest.Analyze(t, owner, "orders.receipts")

	pool := ordersPool(t)
	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))
	sort := listquery.Sort{Key: "date", Dir: listquery.Desc}
	list := func(f query.ReceiptFilter) (query.ReceiptScan, error) {
		f.Search = &query.ReceiptSearch{NumberPrefix: "RCT-"}
		return reader.ListReceiptsPage(ctx, tenancy.ID(tid.String()), f, sort, pagination.Cursor{}, 51)
	}
	day := func(s string) *time.Time {
		d, perr := time.Parse(time.DateOnly, s)
		require.NoError(t, perr)
		return &d
	}

	all, err := list(query.ReceiptFilter{})
	require.NoError(t, err)
	require.Len(t, all.Rows, 51, "a text that starts 2,000 receipts is no refusal: the walk fills the page")
	for name, tc := range map[string]struct {
		f    query.ReceiptFilter
		want int
	}{
		"a rep's scope":      {query.ReceiptFilter{RestrictToLeads: true, LeadIDs: []string{scoped.String()}}, 3},
		"a customer":         {query.ReceiptFilter{CustomerLeadID: scoped.String()}, 3},
		"an order":           {query.ReceiptFilter{OrderID: order.String()}, 2},
		"a status":           {query.ReceiptFilter{Statuses: []string{"cancelled"}}, 2},
		"a method of a rep":  {query.ReceiptFilter{Methods: []string{"cash"}, RestrictToLeads: true, LeadIDs: []string{scoped.String()}}, 2},
		"dates of a rep":     {query.ReceiptFilter{ReceivedTo: day("2026-11-30"), RestrictToLeads: true, LeadIDs: []string{scoped.String(), other.String()}}, 1},
		"a scope of nobody":  {query.ReceiptFilter{RestrictToLeads: true, LeadIDs: []string{}}, 0},
		"a scope, other one": {query.ReceiptFilter{RestrictToLeads: true, LeadIDs: []string{uuid.NewString()}}, 0},
	} {
		tc.f.Search = &query.ReceiptSearch{NumberPrefix: "RCT-"}
		require.Len(t, receiptIDsToEnd(t, reader, tid.String(), tc.f, sort, 51), tc.want, name) // a rare filter reads short pages: paged to the end
	}
}

// LF-SB review M5: a typed COMPLETE number is also a prefix of others. 6,000 receipts RCT-10000000 to RCT-10005999 and one RCT-1000, the oldest, so a
// read of the text "RCT-1000" that fills its first pages with the broad prefix's matches must still reach the complete number's receipt when paged
// to the end, in both date orders (the oldest and the newest first), and answer each receipt once.
func TestReceiptList_ACompleteNumberAmongABroadPrefixIsFoundPagedToTheEnd(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tid, customer := uuid.New(), uuid.New()
	owner, q := replicaOwner(t)
	require.NoError(t, q.OrdersIZSeedBroadPrefixReceipts(ctx, ownerseed.OrdersIZSeedBroadPrefixReceiptsParams{TenantID: tid.String(), CustomerLeadID: customer.String()}))
	pgtest.Analyze(t, owner, "orders.receipts")
	complete, err := q.OrdersIZReceiptIDByNumberSeq(ctx, ownerseed.OrdersIZReceiptIDByNumberSeqParams{TenantID: tid.String(), NumberSeq: 1000})
	require.NoError(t, err)

	pool := ordersPool(t)
	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))
	f := query.ReceiptFilter{Search: &query.ReceiptSearch{NumberPrefix: "RCT-1000"}}
	for _, sort := range []listquery.Sort{{Key: "date", Dir: listquery.Desc}, {Key: "date", Dir: listquery.Asc}} {
		got := receiptIDsToEnd(t, reader, tid.String(), f, sort, 51)
		require.Len(t, got, 6001, "%s: the broad prefix's receipts and the complete number's, each once", sort)
		require.Contains(t, got, complete, "%s: the complete number is reached", sort)
	}
}
