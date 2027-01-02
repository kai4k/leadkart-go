//go:build integration

// arch-test:no-timeout-needed — per-test clone database; bounded short transactions.
// arch-test:sql-contract — the sales ledger projection, the target plans and the board reads, on real Postgres under RLS.

package adapters_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
)

// What a member billed is a projection written in the transaction of the invoice and the credit
// note, credited to the order's seller; a company that measures by orders booked reads the orders.
func TestSalesLedger_FollowsTheInvoiceAndTheCreditNote(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	facts := adapters.NewHomeFacts(pool, tx)
	tid, other := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	seller, bystander := memberid.ID(uuid.NewString()), memberid.ID(uuid.NewString())
	billed := commercepolicy.TargetsBilled

	invID := seedInvoiceGraph(t, tx, tid, seller)
	seedInvoiceGraph(t, tx, other, bystander)
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(t.Context(), tid, invID)
	require.NoError(t, err)
	sub, grand := inv.SubtotalPaise(), inv.GrandTotalPaise()

	from, to := nowUTC().Add(-time.Hour), nowUTC().Add(time.Hour)
	all := homefacts.MemberRestriction{All: true}
	got, err := facts.MemberSales(t.Context(), tenancy.ID(tid), all, billed, from, to)
	require.NoError(t, err)
	require.Equal(t, map[string]int64{seller.String(): sub}, got, "the seller of the order, this company only")

	require.NoError(t, mintNote(t, tx, adapters.NewCreditNoteRepository(pool, tx), tid, invID, invoicenumber.KindCreditNote, grand/2))
	got, err = facts.MemberSales(t.Context(), tenancy.ID(tid), all, billed, from, to)
	require.NoError(t, err)
	// the credit's pre-tax share comes off: grand/2 of a grand total whose pre-tax part is sub
	credited := (float64(grand/2) * float64(sub)) / float64(grand)
	require.InDelta(t, float64(sub)-credited, float64(got[seller.String()]), 1)

	item := inv.LineItems()[0]
	noted := creditOf(grand / 2).Lines[0].ProductID
	period := targetplan.Period("2026-06")
	require.NoError(t, adapters.NewTargetPlanRepository(pool, tx).UpdateByPeriod(t.Context(), tid, period, []memberid.ID{seller}, func(plans map[memberid.ID]*targetplan.Plan) (bool, error) {
		_, err := plans[seller].Set(targetplan.SetInput{Lines: []targetplan.Line{{ProductID: item.ProductID, Quantity: 40}, {ProductID: noted, Quantity: 1}}, Change: targetplan.Change{Actor: seller}, Now: nowUTC()})
		return true, err
	}))
	board, err := adapters.NewTargetReader(pool, tx).Board(t.Context(), tid, query.BoardRequest{
		Basis: billed, PeriodFrom: period.String(), PeriodTo: period.String(), From: from, To: to, Members: []string{seller.String()},
	})
	require.NoError(t, err)
	require.ElementsMatch(t, []query.MemberProductQty{
		{MembershipID: seller.String(), ProductID: item.ProductID, Quantity: int64(item.Quantity)},
		{MembershipID: seller.String(), ProductID: noted, Quantity: -2},
	}, board.Products, "the billed packs the note took back come off its line's product")

	mine, err := facts.MemberSales(t.Context(), tenancy.ID(tid), homefacts.MemberRestriction{Members: []string{bystander.String()}}, billed, from, to)
	require.NoError(t, err)
	require.Empty(t, mine, "a member in scope who sold nothing is absent")

	byDay, err := facts.SalesByDay(t.Context(), tenancy.ID(tid), homefacts.LeadRestriction{}, billed, from, to)
	require.NoError(t, err)
	require.Len(t, byDay, 1)

	// booked counts the order's pre-tax value for its seller; a credit note does not lower it
	booked, err := facts.MemberSales(t.Context(), tid, all, commercepolicy.TargetsBooked, from, to)
	require.NoError(t, err)
	require.Equal(t, map[string]int64{seller.String(): sub}, booked)
}

// A month's plans are saved together under per-plan versions; the board reads the plans and
// the achievement in one transaction, and the history keeps every version.
func TestTargetPlans_SaveReadAndKeepHistory(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewTargetPlanRepository(pool, tx)
	reader := adapters.NewTargetReader(pool, tx)
	facts := adapters.NewHomeFacts(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	manager, rep, linesOnly := memberid.ID(uuid.NewString()), memberid.ID(uuid.NewString()), memberid.ID(uuid.NewString())
	product := uuid.NewString()
	period := targetplan.Period("2026-06")
	now := nowUTC()
	ten := int64(1000000)

	save := func(m memberid.ID, value *int64, expected int, lines ...targetplan.Line) error {
		return repo.UpdateByPeriod(t.Context(), tid, period, []memberid.ID{m}, func(plans map[memberid.ID]*targetplan.Plan) (bool, error) {
			_, err := plans[m].Set(targetplan.SetInput{ValuePaise: value, Lines: lines, ExpectedVersion: expected, Change: targetplan.Change{Actor: manager, Reason: "set"}, Now: now})
			return true, err
		})
	}
	require.NoError(t, save(rep, &ten, 0, targetplan.Line{ProductID: product, Quantity: 40}))
	require.ErrorIs(t, save(rep, &ten, 0), targetplan.ErrVersionConflict, "a stale version is refused")
	require.NoError(t, save(linesOnly, nil, 0, targetplan.Line{ProductID: product, Quantity: 5}))

	set, err := reader.SetMembers(t.Context(), tenancy.ID(tid), period.String(), []string{rep.String(), linesOnly.String(), manager.String()})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{rep.String(): true, linesOnly.String(): true}, set, "a value or product lines is a target; none is none")

	require.NoError(t, save(rep, nil, 1), "clearing keeps the plan")

	data, err := reader.Board(t.Context(), tenancy.ID(tid), query.BoardRequest{
		Basis: commercepolicy.TargetsBilled, PeriodFrom: "2026-06", PeriodTo: "2026-06",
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

	goals, err := facts.Goals(t.Context(), tenancy.ID(tid), period.String(), homefacts.MemberRestriction{All: true})
	require.NoError(t, err)
	require.Empty(t, goals, "a cleared target is no goal")
	set, err = reader.SetMembers(t.Context(), tenancy.ID(tid), period.String(), []string{rep.String()})
	require.NoError(t, err)
	require.Empty(t, set, "a cleared target is no longer set")
}

// Review TGR-M1: one stored plan, changed under its row lock: the new version, its history row,
// who changed it on reload; a plan that does not exist is ErrNotFound.
func TestTargetPlans_UpdateByID(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewTargetPlanRepository(pool, tx)
	reader := adapters.NewTargetReader(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	manager, rep := memberid.ID(uuid.NewString()), memberid.ID(uuid.NewString())
	period := targetplan.Period("2026-07")
	now := nowUTC()
	v := func(n int64) *int64 { return &n }

	var planID targetplan.ID
	require.NoError(t, repo.UpdateByPeriod(t.Context(), tid, period, []memberid.ID{rep}, func(plans map[memberid.ID]*targetplan.Plan) (bool, error) {
		planID = plans[rep].ID()
		_, err := plans[rep].Set(targetplan.SetInput{ValuePaise: v(100), Change: targetplan.Change{Actor: manager}, Now: now})
		return true, err
	}))
	require.NoError(t, repo.UpdateByID(t.Context(), tid, planID, func(p *targetplan.Plan) (bool, error) {
		require.Equal(t, manager, p.UpdatedBy(), "who last changed it survives a reload")
		require.Equal(t, 1, p.Version())
		_, err := p.Set(targetplan.SetInput{ValuePaise: v(200), ExpectedVersion: 1, Change: targetplan.Change{Actor: manager, Reason: "raised"}, Now: now})
		return true, err
	}))
	history, err := reader.History(t.Context(), tenancy.ID(tid), rep.String(), period.String())
	require.NoError(t, err)
	require.Len(t, history, 2)
	require.Equal(t, "raised", history[0].Reason)
	require.EqualValues(t, 200, *history[0].ValuePaise)
	foreign, err := reader.History(t.Context(), tenancy.ID(uuid.NewString()), rep.String(), period.String())
	require.NoError(t, err)
	require.Empty(t, foreign, "another company reads no trail")

	require.ErrorIs(t, repo.UpdateByID(t.Context(), tid, targetplan.ID(uuid.NewString()), func(*targetplan.Plan) (bool, error) { return true, nil }), targetplan.ErrNotFound)
	require.ErrorIs(t, repo.UpdateByID(t.Context(), tenancy.ID(uuid.NewString()), planID, func(*targetplan.Plan) (bool, error) { return true, nil }),
		targetplan.ErrNotFound, "another company's plan is not found")
}

// Review TGR-I3: two first saves of the same member-month at once. One commits; the other is a
// version conflict naming the member and the stored version, never a unique-violation 500.
func TestTargetPlans_ConcurrentFirstSaves_OneWinsTheOtherConflicts(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewTargetPlanRepository(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	rep := memberid.ID(uuid.NewString())
	period := targetplan.Period("2026-12")
	now := nowUTC()

	start := make(chan struct{})
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Go(func() {
			<-start
			value := int64(1000 * (i + 1))
			errs[i] = repo.UpdateByPeriod(t.Context(), tid, period, []memberid.ID{rep}, func(plans map[memberid.ID]*targetplan.Plan) (bool, error) {
				_, err := plans[rep].Set(targetplan.SetInput{ValuePaise: &value, Now: now})
				return true, err
			})
		})
	}
	close(start)
	wg.Wait()

	// The loser either raced the insert (it read no row, then found the winner's: StaleError with
	// the stored version) or started after the winner committed (it locked the row at version 1
	// and its expected 0 is stale): a version conflict either way.
	var won, lost int
	for _, err := range errs {
		var stale *targetplan.StaleError
		switch {
		case err == nil:
			won++
		case errors.Is(err, targetplan.ErrVersionConflict):
			lost++
			if errors.As(err, &stale) {
				require.Equal(t, rep, stale.MembershipID)
				require.Equal(t, 1, stale.CurrentVersion, "the version the winner stored")
			}
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	require.Equal(t, 1, won, "errs = %v", errs)
	require.Equal(t, 1, lost)
}

// Review TGR-I7: a quarter spread over its months is one transaction: a conflict in the last month
// leaves the first two unsaved.
func TestSetTargets_AcrossMonths_IsOneTransaction(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewTargetPlanRepository(pool, tx)
	reader := adapters.NewTargetReader(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	manager, rep := uuid.NewString(), uuid.NewString()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	now := func() time.Time { return time.Date(2026, 11, 15, 8, 0, 0, 0, time.UTC) }
	h := command.NewSetTargetsHandler(tx, repo, onePerson{id: rep}, noProducts{}, func(context.Context, tenancy.ID) (int, error) { return 330, nil }, now)
	nodes, err := underMe{manager: manager, rep: rep}.Subtree(ctx, tenancy.ID(tid.String()), manager)
	require.NoError(t, err)
	reach := leadscope.ResolveReach(leadscope.ReachInput{MembershipID: manager, Team: true}, nodes)
	v := func(n int64) *int64 { return &n }
	spread := func(marchVersion int) command.SetTargetsCommand {
		return command.SetTargetsCommand{TenantID: tid, Actor: memberid.ID(manager), Reach: reach, Plans: []command.TargetPlanInput{
			{MembershipID: rep, Period: "2027-01", ValuePaise: v(100)},
			{MembershipID: rep, Period: "2027-02", ValuePaise: v(100)},
			{MembershipID: rep, Period: "2027-03", ValuePaise: v(101), ExpectedVersion: marchVersion},
		}}
	}
	var vc *command.VersionConflictError
	require.ErrorAs(t, h.Handle(ctx, spread(3)), &vc)
	require.Equal(t, "2027-03", vc.Period)
	set, err := reader.SetMembers(t.Context(), tenancy.ID(tid), "2027-01", []string{rep})
	require.NoError(t, err)
	require.Empty(t, set, "January was rolled back with March")

	require.NoError(t, h.Handle(ctx, spread(0)))
	for _, m := range []string{"2027-01", "2027-02", "2027-03"} {
		set, err := reader.SetMembers(t.Context(), tenancy.ID(tid), m, []string{rep})
		require.NoError(t, err)
		require.True(t, set[rep], "%s saved with the others", m)
	}
}

// onePerson is a company of one active rep.
type onePerson struct{ id string }

func (p onePerson) Members(_ context.Context, _ tenancy.ID, ids []string, _ bool) ([]targetplan.Member, error) {
	if slices.Contains(ids, p.id) {
		return []targetplan.Member{{MembershipID: p.id, Name: "Rep", Active: true, Rank: 50}}, nil
	}
	return nil, nil
}

func (p onePerson) Sellers(context.Context, tenancy.ID, []string) (map[string]bool, error) {
	return map[string]bool{p.id: true}, nil
}

type noProducts struct{}

func (noProducts) ProductNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return map[string]string{}, nil
}
func (noProducts) ActiveProducts(context.Context, tenancy.ID, []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

// underMe is a tree of a manager and their rep.
type underMe struct{ manager, rep string }

func (u underMe) Subtree(_ context.Context, _ tenancy.ID, id string) ([]hierarchy.Node, error) {
	if id != u.manager {
		return []hierarchy.Node{{ID: id}}, nil
	}
	return []hierarchy.Node{{ID: u.manager}, {ID: u.rep, Depth: 1}}, nil
}

// Two grids that name the same members in opposite order must not deadlock: the repository locks
// and writes in one order (the member id's), whatever order the caller asked in.
func TestTargetPlanRepository_UpdateByPeriodLocksInOneOrder(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewTargetPlanRepository(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	a, b := memberid.ID(uuid.NewString()), memberid.ID(uuid.NewString())
	period := targetplan.Period("2026-11")
	now := nowUTC()

	for round := range 10 {
		period = targetplan.Period(fmt.Sprintf("2027-%02d", round+1))
		start := make(chan struct{})
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i, order := range [][]memberid.ID{{a, b}, {b, a}} {
			wg.Go(func() {
				<-start
				value := int64(100 * (i + 1))
				errs[i] = repo.UpdateByPeriod(t.Context(), tid, period, order, func(plans map[memberid.ID]*targetplan.Plan) (bool, error) {
					for _, m := range order {
						if _, err := plans[m].Set(targetplan.SetInput{ValuePaise: &value, Now: now}); err != nil {
							return false, err
						}
					}
					return true, nil
				})
			})
		}
		close(start)
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				require.ErrorIs(t, err, targetplan.ErrVersionConflict, "round %d: a lost race is a version conflict, never a deadlock: %v", round, errs)
			}
		}
	}
}
