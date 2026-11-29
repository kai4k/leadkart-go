//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; bounded short transactions.
// arch-test:sql-contract — the sales ledger projection, the target plans and the board reads, on real Postgres under RLS.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
)

// What a member billed is a projection written in the transaction of the invoice and the credit
// note, credited to the order's seller; a company that measures by orders booked reads the orders.
func TestSalesLedger_FollowsTheInvoiceAndTheCreditNote(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	facts := adapters.NewHomeFacts(pool, tx)
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	seller, bystander := membership.ID(uuid.NewString()), membership.ID(uuid.NewString())

	invID := seedInvoiceGraph(t, tx, tid, seller)
	seedInvoiceGraph(t, tx, other, bystander)
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(t.Context(), tid, invID)
	require.NoError(t, err)
	sub, grand := inv.SubtotalPaise(), inv.GrandTotalPaise()

	from, to := nowUTC().Add(-time.Hour), nowUTC().Add(time.Hour)
	all := homefacts.MemberRestriction{All: true}
	got, err := facts.MemberSales(t.Context(), tenancy.ID(tid), all, from, to)
	require.NoError(t, err)
	require.Equal(t, map[string]int64{seller.String(): sub}, got, "the seller of the order, this company only")

	require.NoError(t, mintNote(t, tx, adapters.NewCreditNoteRepository(pool, tx), tid, invID, invoicenumber.KindCreditNote, grand/2))
	got, err = facts.MemberSales(t.Context(), tenancy.ID(tid), all, from, to)
	require.NoError(t, err)
	// the credit's pre-tax share comes off: grand/2 of a grand total whose pre-tax part is sub
	credited := (float64(grand/2) * float64(sub)) / float64(grand)
	require.InDelta(t, float64(sub)-credited, float64(got[seller.String()]), 1)

	mine, err := facts.MemberSales(t.Context(), tenancy.ID(tid), homefacts.MemberRestriction{Members: []string{bystander.String()}}, from, to)
	require.NoError(t, err)
	require.Empty(t, mine, "a member in scope who sold nothing is absent")

	byDay, err := facts.SalesByDay(t.Context(), tenancy.ID(tid), homefacts.LeadRestriction{}, from, to)
	require.NoError(t, err)
	require.Len(t, byDay, 1)
}

// A month's plans are saved together under per-plan versions; the board reads the plans and
// the achievement in one transaction, and the history keeps every version.
func TestTargetPlans_SaveReadAndKeepHistory(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewTargetPlanRepository(pool, tx)
	reader := adapters.NewTargetReader(pool, tx)
	tid := tenant.ID(uuid.NewString())
	manager, rep := membership.ID(uuid.NewString()), membership.ID(uuid.NewString())
	product := uuid.NewString()
	period := targetplan.Period("2026-06")
	now := nowUTC()
	ten := int64(1000000)

	save := func(value *int64, expected int, lines ...targetplan.Line) error {
		return repo.UpdateMonth(t.Context(), tid, period, []membership.ID{rep}, func(m map[membership.ID]*targetplan.Plan) (bool, error) {
			_, err := m[rep].Set(targetplan.SetInput{ValuePaise: value, Lines: lines, ExpectedVersion: expected, Change: targetplan.Change{Actor: manager, Reason: "set"}, Now: now})
			return true, err
		})
	}
	require.NoError(t, save(&ten, 0, targetplan.Line{ProductID: product, Quantity: 40}))
	require.ErrorIs(t, save(&ten, 0), targetplan.ErrVersionConflict, "a stale version is refused")
	require.NoError(t, save(nil, 1), "clearing keeps the plan")

	data, err := reader.Board(t.Context(), tenancy.ID(tid), query.BoardRequest{
		Basis: query.BasisBilled, PeriodFrom: "2026-06", PeriodTo: "2026-06",
		From: now.Add(-time.Hour), To: now.Add(time.Hour), Members: []string{rep.String()},
	})
	require.NoError(t, err)
	require.Len(t, data.Plans, 1)
	require.Nil(t, data.Plans[0].ValuePaise, "cleared, not deleted")
	require.Equal(t, 2, data.Plans[0].Version)
	require.Empty(t, data.Lines, "the cleared plan has no lines either")

	history, err := reader.History(t.Context(), tenancy.ID(tid), rep.String(), period.String())
	require.NoError(t, err)
	require.Len(t, history, 2)
	require.Equal(t, 2, history[0].Version, "newest first")
	require.Equal(t, 1, history[1].Version)
	require.Equal(t, manager.String(), history[1].ChangedBy)
	require.Len(t, history[1].Lines, 1)

	goals, err := reader.Goals(t.Context(), tenancy.ID(tid), period.String(), nil, true)
	require.NoError(t, err)
	require.Empty(t, goals, "a cleared target is no goal")
}
