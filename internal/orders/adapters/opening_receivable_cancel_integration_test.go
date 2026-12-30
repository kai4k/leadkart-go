//go:build integration

// arch-test:no-timeout-needed — every command runs under cancelOpening's or the books' bounded context.
// arch-test:sql-contract — cancel: the entry, its receivable, its keys and the statement, under tenant isolation.
package adapters_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

func (b moneyBooks) cancelOpening(id openingreceivable.ID) error {
	h := command.NewCancelOpeningReceivableHandler(b.tx, b.accounts(), adapters.NewOpeningReceivableRepository(b.pool, b.tx), time.Now)
	ctx, cancel := context.WithTimeout(b.ctx, 20*time.Second)
	defer cancel()
	return h.Handle(ctx, command.CancelOpeningReceivableCommand{
		TenantID: b.tid, OpeningReceivableID: id, Reason: "typed the wrong amount",
		Author: creditapplication.Author{MembershipID: b.actor},
	})
}

func (b moneyBooks) postOpeningBill(lead, number string, open int64) *openingreceivable.OpeningReceivable {
	b.t.Helper()
	o, err := openingreceivable.New(openingreceivable.NewInput{ID: openingreceivable.ID(uuid.NewString()), TenantID: b.tid, CustomerLeadID: lead,
		Kind: openingreceivable.KindBill, Number: number, BillDate: time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC), TermsDays: 30,
		OpenPaise: open, ImportID: uuid.NewString(), Actor: b.actor, Now: nowUTC()})
	require.NoError(b.t, err)
	require.NoError(b.t, adapters.NewOpeningReceivableRepository(b.pool, b.tx).AddMany(b.ctx, b.tid, []*openingreceivable.OpeningReceivable{o}))
	return o
}

// A cancelled entry is kept as history, counts for nothing, and its bill number can be posted again.
func TestOpeningReceivables_ACancelledEntryIsKeptAndCanBePostedAgain(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	repo := adapters.NewOpeningReceivableRepository(b.pool, b.tx)
	wrong := b.postOpeningBill(lead, "OB-1", 30_000)

	require.NoError(t, b.cancelOpening(wrong.ID()))

	got, err := repo.GetByID(b.ctx, b.tid, wrong.ID())
	require.NoError(t, err)
	require.False(t, got.CancelledAt().IsZero())
	require.Equal(t, "typed the wrong amount", got.CancelReason())
	require.Equal(t, b.actor, got.CancelledBy())
	require.Equal(t, int64(30_000), got.OpenPaise(), "the imported value stays")
	require.Zero(t, b.receivableOf(wrong.ID().String()).outstanding)

	keyed, err := repo.ListIDsByKey(b.ctx, b.tid, []openingreceivable.Key{got.Key()})
	require.NoError(t, err)
	require.Empty(t, keyed, "the cancelled entry no longer holds its number")

	again := b.postOpeningBill(lead, "OB-1", 25_000)
	keyed, err = repo.ListIDsByKey(b.ctx, b.tid, []openingreceivable.Key{got.Key()})
	require.NoError(t, err)
	require.Equal(t, map[openingreceivable.Key]openingreceivable.ID{got.Key(): again.ID()}, keyed)

	require.NoError(t, b.cancelOpening(wrong.ID()), "a repeated cancel changes nothing")

	window := query.StatementWindow{From: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		OffsetMinutes: 330, MaxLines: 100, MaxBills: 100}
	facts, err := adapters.NewCreditReader(b.pool, b.tx).CustomerStatement(b.ctx, b.tid, lead, window)
	require.NoError(t, err)
	require.Len(t, facts.Lines, 1, "the cancelled entry was never owed")
	require.Equal(t, int64(25_000), facts.Lines[0].DebitPaise)
	require.Len(t, facts.OpenBills, 1)
}

// An entry money has touched stays: cancelling it would leave the applied credit on nothing.
func TestOpeningReceivables_AnEntryWithCreditAppliedIsNotCancelled(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	bill := b.postOpeningBill(lead, "OB-1", 30_000)
	_, err := b.recordReceipt().Handle(b.ctx, command.RecordReceiptCommand{TenantID: b.tid, By: b.actor,
		Author: creditapplication.Author{MembershipID: b.actor}, CustomerLeadID: lead, AmountPaise: 1_000, Method: "neft",
		Applications: []creditapplication.Line{{TargetKind: creditapplication.TargetOpening, TargetID: bill.ID().String(), AmountPaise: 1_000}}})
	require.NoError(t, err)

	require.ErrorIs(t, b.cancelOpening(bill.ID()), openingreceivable.ErrSettled)

	require.Equal(t, int64(29_000), b.receivableOf(bill.ID().String()).outstanding)
}

// A customer whose only entry was typed on the wrong lead has no commerce once it is cancelled.
func TestOpeningReceivables_ACancelledEntryIsNotCommerce(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	standing := adapters.NewCustomerStandingRepository(b.pool, b.tx)
	has := func() (got bool) {
		require.NoError(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) (err error) {
			got, err = standing.HasCommerce(ctx, b.tid, lead)
			return err
		}))
		return got
	}
	wrong := b.postOpeningBill(lead, "OB-1", 30_000)
	require.True(t, has())

	require.NoError(t, b.cancelOpening(wrong.ID()))

	require.False(t, has())
}

// An application reversed before the cancel stays on the statement, still naming the bill it was set against.
func TestOpeningReceivables_AReversedApplicationStillNamesTheCancelledBill(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	bill := b.postOpeningBill(lead, "OB-1", 30_000)
	r, err := b.recordReceipt().Handle(b.ctx, command.RecordReceiptCommand{TenantID: b.tid, By: b.actor,
		Author: creditapplication.Author{MembershipID: b.actor}, CustomerLeadID: lead, AmountPaise: 1_000, Method: "neft",
		Applications: []creditapplication.Line{{TargetKind: creditapplication.TargetOpening, TargetID: bill.ID().String(), AmountPaise: 1_000}}})
	require.NoError(t, err)
	_, err = b.reverseApplication(b.tx).Handle(b.ctx, command.ReverseCreditApplicationCommand{TenantID: b.tid,
		Author: creditapplication.Author{MembershipID: b.actor}, ApplicationID: b.onlyLiveApplication(r.ReceiptID).ID(), Reason: "wrong bill"})
	require.NoError(t, err)

	require.NoError(t, b.cancelOpening(bill.ID()))

	facts, err := adapters.NewCreditReader(b.pool, b.tx).CustomerStatement(b.ctx, b.tid, lead, query.StatementWindow{
		From: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		OffsetMinutes: 330, MaxLines: 100, MaxBills: 100})
	require.NoError(t, err)
	applications := 0
	for _, l := range facts.Lines {
		require.NotEqual(t, "opening", l.Kind, "the cancelled entry was never owed")
		if l.AppliedPaise != 0 {
			applications++
			require.Equal(t, "OB-1", l.Reference)
		}
	}
	require.Equal(t, 2, applications)
}

// Row-level security hides other companies' rows from a role that has not said it is the platform, so a
// rollback guard that looks first would find nothing and let the cancellations be dropped.
func TestOpeningReceivables_TheRollbackGuardLooksAcrossCompanies(t *testing.T) {
	t.Parallel()
	sql, err := os.ReadFile("../../../migrations/20261231901004_orders_opening_receivable_cancel.sql")
	require.NoError(t, err)

	_, down, found := strings.Cut(string(sql), "-- +goose Down")
	require.True(t, found)
	before, _, found := strings.Cut(down, "FROM orders.opening_receivables WHERE cancelled_at IS NOT NULL")
	require.True(t, found, "the rollback must refuse while cancelled rows exist")
	require.Contains(t, before, "set_config('app.is_platform', 'true', true)")
}
