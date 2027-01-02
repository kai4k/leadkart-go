//go:build integration

// arch-test:no-timeout-needed — per-test clone database; seeding is a bounded loop of short txs.
// arch-test:sql-contract — the receivable a bounce charge leaves when its order is cancelled unbilled, on real Postgres under RLS.

package adapters_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// An unbilled order that is cancelled has no receivable of its own, so the bounce charge on it is owed as a
// receivable of the customer, whichever of the bounce and the cancel comes first.
func TestBounceCharge_OnACancelledUnbilledOrderIsStillOwed(t *testing.T) {
	t.Parallel()
	for name, cancelFirst := range map[string]bool{"cancelled after the bounce": false, "cancelled before the bounce": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newMoneyBooks(t)
			lead := uuid.NewString()
			o := b.newOrder(lead)
			id := b.cheque(lead, true, o)
			charge := int64(35_000)
			bounce := func() {
				require.NoError(t, command.NewBounceChequeHandler(b.tx, b.accounts(), adapters.NewChequeRepository(b.pool, b.tx),
					adapters.NewPaymentRepository(b.pool, b.tx), adapters.NewOrderRepository(b.pool, b.tx), adapters.NewOutboxEnqueuer(),
					adapters.NewPolicyReplicaRepository(b.pool, b.tx), time.Now, b.newPayID).
					Handle(b.ctx, command.BounceChequeCommand{TenantID: b.tid, ChequeID: id, Reason: cheque.ReasonInsufficientFunds,
						CustomerChargePaise: &charge, By: b.actor}))
			}
			cancel := func() { require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyKeepAsAdvance, nil)) }
			if cancelFirst { // only a late return memo finds the order cancelled: a cheque in hand stops the cancel
				require.NoError(t, b.clearCheque(b.tx).Handle(b.ctx, command.ClearChequeCommand{TenantID: b.tid, ChequeID: id, By: b.actor}))
				cancel()
				bounce()
			} else {
				bounce()
				cancel()
			}

			open, err := adapters.NewReceivableStore(b.pool, b.tx).ListOpen(b.ctx, b.tid, query.ReceivableFilter{CustomerLeadID: lead}, pagination.Cursor{}, 10)
			require.NoError(t, err)
			require.Len(t, open, 1)
			require.Equal(t, query.DocumentOpening, open[0].DocumentKind)
			require.Equal(t, charge, open[0].OutstandingPaise)

			facts, err := adapters.NewCreditReader(b.pool, b.tx).CustomerStatement(b.ctx, b.tid, lead, query.StatementWindow{
				From: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
				OffsetMinutes: 330, MaxLines: 100, MaxBills: 100})
			require.NoError(t, err)
			require.True(t, slices.ContainsFunc(facts.Lines, func(l query.StatementLine) bool {
				return l.Kind == "bounce_charge" && l.DebitPaise == charge
			}), "the statement names the charge")
		})
	}
}
