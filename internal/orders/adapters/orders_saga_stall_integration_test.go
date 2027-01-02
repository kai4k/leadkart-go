//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.

package adapters_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/orderstest/seeddb"
)

// Each cause counts what has waited 6 minutes, not what has waited 4, across companies.
func TestOrderRepository_StallCounters_CountOnlyWaitsPastTheCutoff(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewOrderRepository(pool, tx)
	// a clock no other test writes: theirs are all later. An earlier run's rows stay, so counts are read as deltas.
	now := time.Date(1990, 1, 1, 12, 0, 0, 0, time.UTC)
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(t.Context()) })
	seed := seeddb.New(owner)

	counters := adapters.NewReceivableScanRepository(pool, tx).StallCounters()
	counts := func() map[string]int64 {
		t.Helper()
		out := map[string]int64{}
		for name, count := range counters {
			n, err := count(t.Context(), now.Add(-messaging.SagaStallAfter))
			require.NoError(t, err, name)
			out[name] = n
		}
		return out
	}
	before := counts()

	for _, age := range []time.Duration{6 * time.Minute, 4 * time.Minute} {
		at := now.Add(-age)
		tid := tenancy.ID(uuid.NewString())
		seq := time.Duration(0)
		order := func() string {
			seq++ // the order's number comes from its time
			return seedOrderAt(t, repo, tid, uuid.NewString(), at.Add(-seq*time.Microsecond)).ID().String()
		}
		member := pgconv.PgUUID(uuid.New())
		stamp := pgconv.PgRequiredTimestamp(at)
		orderID := func() pgtype.UUID { return pgconv.PgUUID(uuid.MustParse(order())) }
		receipt := func(orderID pgtype.UUID, earmark string, cancelled bool) pgtype.UUID {
			t.Helper()
			p := seeddb.SeedReceiptParams{ID: pgconv.PgUUID(uuid.New()), TenantID: pgconv.PgUUID(uuid.MustParse(tid.String())),
				NumberSeq: time.Now().UnixNano(), CustomerLeadID: member, OrderID: orderID, Earmark: earmark, At: stamp, MemberID: member}
			if cancelled {
				p.CancelledAt, p.CancelReason, p.CancelledBy = stamp, "keyed twice", member
			}
			require.NoError(t, seed.SeedReceipt(t.Context(), p))
			return p.ID
		}

		receipt(orderID(), "pending", false)
		held := orderID()
		require.NoError(t, seed.SeedOrderInvoiced(t.Context(), seeddb.SeedOrderInvoicedParams{At: stamp, ID: held}))
		receipt(held, "held", false)
		named := orderID()
		require.NoError(t, seed.SeedOrderAdvanceReceipt(t.Context(), seeddb.SeedOrderAdvanceReceiptParams{ReceiptID: receipt(named, "applied", true), ID: named}))
		require.NoError(t, seed.SeedOrderCancelled(t.Context(), seeddb.SeedOrderCancelledParams{At: stamp, MemberID: member, ID: orderID()}))
		require.NoError(t, seed.SeedOrderStockRelease(t.Context(), seeddb.SeedOrderStockReleaseParams{At: stamp, MemberID: member, ID: orderID()}))
		require.NoError(t, seed.SeedOrderAwaitingStock(t.Context(), seeddb.SeedOrderAwaitingStockParams{At: stamp, MemberID: member, ID: orderID()}))

		notes := adapters.NewCreditNoteRepository(pool, tx)
		invID := seedInvoiceGraph(t, tx, tid, memberid.ID(uuid.NewString()))
		credit := creditOf(5000)
		credit.Lines[0].Returns = []creditnote.Return{{BatchID: uuid.NewString(), Qty: 1, Condition: creditnote.ConditionSaleable}}
		require.NoError(t, mintCredit(t, tx, notes, tid, invID, invoicenumber.KindCreditNote, credit))
		minted, err := notes.ListByInvoice(t.Context(), tid, invID)
		require.NoError(t, err)
		require.NoError(t, notes.UpdateByID(t.Context(), tid, minted[0].ID(), func(r *creditnote.Restock) (bool, error) {
			return true, r.Resend(at)
		}))
		require.NoError(t, mintCredit(t, tx, notes, tid, invID, invoicenumber.KindCreditNote, credit))
		both, err := notes.ListByInvoice(t.Context(), tid, invID)
		require.NoError(t, err)
		reversing := both[slices.IndexFunc(both, func(n *creditnote.CreditNote) bool { return n.ID() != minted[0].ID() })]
		require.NoError(t, notes.UpdateByID(t.Context(), tid, reversing.ID(), func(r *creditnote.Restock) (bool, error) {
			r.MarkRestocked(at)
			return true, r.RequestReversal(creditnote.Reversal{RequestID: uuid.NewString(), RequestedBy: memberid.ID(uuid.NewString()), Reason: "keyed twice", RequestedAt: at})
		}))
	}

	after := counts()
	require.Len(t, after, 8)
	for name, n := range after {
		require.Equal(t, int64(1), n-before[name], "%s: the one waiting 6 minutes only", name)
	}
}
