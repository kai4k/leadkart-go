//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// The counts' SQL predicates are the domain rule's mirror (lane OA round 1): the open opening receivables
// the receivables list shows are the kind's records, and the bills among them imported without a number
// (the domain's bill_number gap) are its incomplete ones and the rows ?missing=bill_number opens. A bill
// is owed until credit is applied to it (plan 2 Task 11): the customer's opening credit covers it only once
// applied, and then it is neither listed nor counted.
//
// SQL-contract: CompletenessOpeningReceivableCounts against OpeningReceivable.MissingFields and
// ListReceivablesPage's missing_bill_number filter.
func TestCompletenessCounts_Orders_MatchTheDomain(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	repo := adapters.NewOpeningReceivableRepository(b.pool, b.tx)
	post := func(lead string, kind openingreceivable.Kind, number string, open int64) *openingreceivable.OpeningReceivable {
		o, err := openingreceivable.New(openingreceivable.NewInput{
			ID: openingreceivable.ID(uuid.NewString()), TenantID: b.tid, CustomerLeadID: lead, Kind: kind, Number: number,
			BillDate: date(t, "2026-04-10"), OpenPaise: open, ImportID: uuid.NewString(), Actor: b.actor, Now: nowUTC(),
		})
		require.NoError(t, err)
		require.NoError(t, repo.AddMany(b.ctx, b.tid, []*openingreceivable.OpeningReceivable{o}))
		return o
	}
	a, c := uuid.NewString(), uuid.NewString()
	gap := post(a, openingreceivable.KindBill, "", 30_000)
	post(a, openingreceivable.KindBill, "INV-1", 30_000)
	post(a, openingreceivable.KindDifference, "", 30_000)
	covered := post(c, openingreceivable.KindBill, "", 10_000)
	credit := post(c, openingreceivable.KindOnAccount, "", -10_000)

	require.Equal(t, []string{openingreceivable.FieldBillNumber}, completeness.Fields(gap.MissingFields()))
	counts := adapters.NewCompletenessCounts(b.pool, b.tx)
	store := adapters.NewReceivableStore(b.pool, b.tx)
	requireCounts := func(records, incomplete int64, why string) {
		t.Helper()
		totals, byField, err := counts.Counts(b.ctx, tenancy.ID(b.tid.String()))
		require.NoError(t, err)
		require.Equal(t, []completeness.Total{{Kind: completeness.KindOpeningReceivable, Records: records, Incomplete: incomplete}}, totals, why)
		require.Equal(t, []completeness.Count{{Kind: completeness.KindOpeningReceivable, Field: openingreceivable.FieldBillNumber, Records: incomplete}}, byField, why)
		listed, err := store.ListOpen(b.ctx, b.tid, query.ReceivableFilter{}, pagination.Cursor{}, 10)
		require.NoError(t, err)
		require.Len(t, listed, int(records), "the records are the rows the list shows (%s)", why)
		gaps, err := store.ListOpen(b.ctx, b.tid, query.ReceivableFilter{MissingBillNumber: true}, pagination.Cursor{}, 10)
		require.NoError(t, err)
		require.Len(t, gaps, int(incomplete), why)
	}
	requireCounts(4, 2, "unapplied, the on-account credit covers no bill: c's numberless bill is owed")

	require.NoError(t, b.addApplications(c, b.batch(c, creditapplication.SourceOpening, credit.ID().String(),
		creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: covered.ID().String(), AmountPaise: 10_000})))
	requireCounts(3, 1, "applied, the credit clears c's bill: it is not owed")
	gaps, err := store.ListOpen(b.ctx, b.tid, query.ReceivableFilter{MissingBillNumber: true}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Equal(t, gap.ID().String(), gaps[0].OpeningReceivableID)
}
