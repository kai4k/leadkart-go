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
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// The counts' SQL predicates are the domain rule's mirror (lane OA round 1): the open opening receivables
// the receivables list shows are the kind's records, and the bills among them imported without a number
// (the domain's bill_number gap) are its incomplete ones and the rows ?missing=bill_number opens. A bill
// the customer's opening credit covers is neither listed nor counted.
//
// SQL-contract: CompletenessOpeningReceivableCounts against OpeningReceivable.MissingFields and
// ListReceivablesPage's missing_bill_number filter.
func TestCompletenessCounts_Orders_MatchTheDomain(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid := tenant.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	repo := adapters.NewOpeningReceivableRepository(pool, tx)
	post := func(lead string, kind openingreceivable.Kind, number string, open int64) *openingreceivable.OpeningReceivable {
		o, err := openingreceivable.New(openingreceivable.NewInput{
			ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: lead, Kind: kind, Number: number,
			BillDate: date(t, "2026-04-10"), OpenPaise: open, ImportID: uuid.NewString(), Actor: membership.ID(uuid.NewString()), Now: nowUTC(),
		})
		require.NoError(t, err)
		require.NoError(t, repo.AddMany(ctx, tid, []*openingreceivable.OpeningReceivable{o}))
		return o
	}
	a, b := uuid.NewString(), uuid.NewString()
	gap := post(a, openingreceivable.KindBill, "", 30_000)
	post(a, openingreceivable.KindBill, "INV-1", 30_000)
	post(a, openingreceivable.KindDifference, "", 30_000)
	post(b, openingreceivable.KindBill, "", 10_000)
	post(b, openingreceivable.KindOnAccount, "", -10_000) // covers b's bill: it is not owed

	require.Equal(t, []string{openingreceivable.FieldBillNumber}, completeness.Fields(gap.MissingFields()))
	totals, counts, err := adapters.NewCompletenessCounts(pool, tx).Counts(ctx, tenancy.ID(tid.String()))
	require.NoError(t, err)
	require.Equal(t, []completeness.Total{{Kind: completeness.KindOpeningReceivable, Records: 3, Incomplete: 1}}, totals)
	require.Equal(t, []completeness.Count{{Kind: completeness.KindOpeningReceivable, Field: openingreceivable.FieldBillNumber, Records: 1}}, counts)

	store := adapters.NewReceivableStore(pool, tx)
	listed, err := store.ListOpen(ctx, tid, query.ReceivableFilter{}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, listed, 3, "the records are the rows the list shows")
	gaps, err := store.ListOpen(ctx, tid, query.ReceivableFilter{MissingBillNumber: true}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, gaps, 1)
	require.Equal(t, gap.ID().String(), gaps[0].OpeningReceivableID)
}
