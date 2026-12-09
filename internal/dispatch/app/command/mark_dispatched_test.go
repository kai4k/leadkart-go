package command_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// stepLog is the one place the fake unit of work and both fake steps write to, so a test can
// assert what ran, in what order and inside which transaction.
type stepLog struct{ events []string }

type txMarker struct{}

func (l *stepLog) add(e string) { l.events = append(l.events, e) }

// fakeTenantUoW runs the closure with a ctx marked as "the transaction" and logs begin/end.
type fakeTenantUoW struct{ log *stepLog }

func (u fakeTenantUoW) WithinTenantTx(ctx context.Context, _ string, fn func(context.Context) error) error {
	u.log.add("begin")
	err := fn(context.WithValue(ctx, txMarker{}, true))
	if err != nil {
		u.log.add("rollback")
		return err
	}
	u.log.add("commit")
	return nil
}

// fakeOrderStep is Orders' step: it logs, notes whether it ran inside the transaction, and
// answers err.
type fakeOrderStep struct {
	log   *stepLog
	err   error
	empty bool // the order has no confirmed items
}

func (f fakeOrderStep) MarkOrderDispatched(ctx context.Context, _ tenant.ID, _, _ string, _ membership.ID) ([]command.ProductQuantity, error) {
	f.log.add("order")
	if ctx.Value(txMarker{}) == nil {
		f.log.add("order-outside-tx")
	}
	if f.empty {
		return nil, f.err
	}
	return []command.ProductQuantity{{ProductID: "p1", Quantity: 10}}, f.err
}

// fakeStockStep is Inventory's step, same shape.
type fakeStockStep struct {
	log *stepLog
	err error
}

func (f fakeStockStep) ShipOrderStock(ctx context.Context, _ tenant.ID, _ string, confirmed []command.ProductQuantity, _ membership.ID) error {
	f.log.add("stock")
	if len(confirmed) != 1 || confirmed[0].ProductID != "p1" || confirmed[0].Quantity != 10 {
		f.log.add("stock-without-the-confirmed-quantities")
	}
	if ctx.Value(txMarker{}) == nil {
		f.log.add("stock-outside-tx")
	}
	return f.err
}

// fakeAddress is CRM's step: the customer's address facts. It logs only a read outside the
// transaction.
type fakeAddress struct {
	log   *stepLog
	facts command.AddressFacts
	asked *string
}

func (f fakeAddress) AddressFacts(ctx context.Context, _ tenant.ID, leadID string) (command.AddressFacts, error) {
	if ctx.Value(txMarker{}) == nil {
		f.log.add("address-outside-tx")
	}
	if f.asked != nil {
		*f.asked = leadID
	}
	return f.facts, nil
}

// addressed is a customer with an address and a pincode.
var addressed = command.AddressFacts{Name: "City Medicos", HasAddress: true, HasPincode: true}

func newDispatchHandler(repo *consignmentnotetest.FakeRepository, log *stepLog, orderErr, stockErr error) command.MarkDispatchedHandler {
	return command.NewMarkDispatchedHandler(fakeTenantUoW{log: log}, repo,
		fakeOrderStep{log: log, err: orderErr}, fakeStockStep{log: log, err: stockErr}, fakeAddress{log: log, facts: addressed}, fixedNow)
}

func dispatch(t *testing.T, h command.MarkDispatchedHandler, tID tenant.ID, cnID consignmentnote.ID, actor membership.ID) error {
	t.Helper()
	return h.Handle(t.Context(), command.MarkDispatchedCommand{
		TenantID: tID, ConsignmentNoteID: cnID, DocketNumber: "BDX-1", TransitionedByMembership: actor,
	})
}

func requireStatus(t *testing.T, repo *consignmentnotetest.FakeRepository, tID tenant.ID, cnID consignmentnote.ID, want consignmentnote.Status) {
	t.Helper()
	got, err := repo.GetByID(t.Context(), tID, cnID)
	require.NoError(t, err)
	require.Equal(t, want, got.Status())
}

// ADR 0072: the order and the stock move inside the note's own transaction, in that order,
// and the note moves last.
func TestMarkDispatchedHandler_OrderThenStockThenNoteInOneTransaction(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	log := &stepLog{}

	require.NoError(t, dispatch(t, newDispatchHandler(repo, log, nil, nil), tID, cnID, actor))

	require.Equal(t, []string{"begin", "order", "stock", "commit"}, log.events,
		"one transaction; both steps ran inside it, never outside")
	requireStatus(t, repo, tID, cnID, consignmentnote.StatusDispatched)
}

// A refusal by either step ends the transaction in a rollback and the note stays pending; a
// refusal by the order step stops before the stock step is asked.
func TestMarkDispatchedHandler_AStepRefusalRollsBackAndLeavesTheNotePending(t *testing.T) {
	t.Parallel()
	boom := errors.New("down")
	for _, c := range []struct {
		name       string
		orderErr   error
		stockErr   error
		want       error
		wantEvents []string
	}{
		{"order has no invoice", command.ErrOrderNotInvoiced, nil, command.ErrOrderNotInvoiced, []string{"begin", "order", "rollback"}},
		{"order in the wrong state", command.ErrOrderNotDispatchable, nil, command.ErrOrderNotDispatchable, []string{"begin", "order", "rollback"}},
		{"stock expired", nil, command.ErrStockExpired, command.ErrStockExpired, []string{"begin", "order", "stock", "rollback"}},
		{"stock not held", nil, command.ErrStockNotHeld, command.ErrStockNotHeld, []string{"begin", "order", "stock", "rollback"}},
		{"stock short or over (mismatch)", nil, command.ErrStockMismatch, command.ErrStockMismatch, []string{"begin", "order", "stock", "rollback"}},
		{"orders read fails", boom, nil, boom, []string{"begin", "order", "rollback"}},
		{"inventory read fails", nil, boom, boom, []string{"begin", "order", "stock", "rollback"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			repo := consignmentnotetest.NewFakeRepository()
			tID, cnID, actor := seedPending(t, repo)
			log := &stepLog{}

			err := dispatch(t, newDispatchHandler(repo, log, c.orderErr, c.stockErr), tID, cnID, actor)

			require.ErrorIs(t, err, c.want)
			require.Equal(t, c.wantEvents, log.events)
			requireStatus(t, repo, tID, cnID, consignmentnote.StatusPending)
		})
	}
}

// An order with no confirmed items has nothing to ship: 409 (the mismatch refusal), not a 500,
// and the stock step is never asked.
func TestMarkDispatchedHandler_AnOrderWithNoConfirmedItemsIsAMismatchNotAnInternalError(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	log := &stepLog{}
	h := command.NewMarkDispatchedHandler(fakeTenantUoW{log: log}, repo,
		fakeOrderStep{log: log, empty: true}, fakeStockStep{log: log}, fakeAddress{log: log, facts: addressed}, fixedNow)

	err := dispatch(t, h, tID, cnID, actor)

	require.ErrorIs(t, err, command.ErrStockMismatch)
	require.Equal(t, []string{"begin", "order", "rollback"}, log.events)
	requireStatus(t, repo, tID, cnID, consignmentnote.StatusPending)
}

// A note already past pending is not judged again and moves nothing: the same docket is a
// success that touches neither the order nor the stock (no second deduction), another docket
// is the domain's refusal.
func TestMarkDispatchedHandler_ANotePastPendingTouchesNothing(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	first := &stepLog{}
	require.NoError(t, dispatch(t, newDispatchHandler(repo, first, nil, nil), tID, cnID, actor))

	// Same docket again, with steps that would refuse everything: nothing is asked.
	again := &stepLog{}
	require.NoError(t, dispatch(t, newDispatchHandler(repo, again, command.ErrOrderNotDispatchable, command.ErrStockExpired), tID, cnID, actor))
	require.Equal(t, []string{"begin", "commit"}, again.events, "no order step, no stock step")

	other := &stepLog{}
	err := newDispatchHandler(repo, other, nil, nil).Handle(t.Context(), command.MarkDispatchedCommand{
		TenantID: tID, ConsignmentNoteID: cnID, DocketNumber: "OTHER-DOCKET", TransitionedByMembership: actor,
	})
	require.Error(t, err)
	require.NotContains(t, other.events, "order")
	require.NotContains(t, other.events, "stock")
	requireStatus(t, repo, tID, cnID, consignmentnote.StatusDispatched)
}

func TestMarkDispatchedHandler_UnknownNoteIsNotFoundAndMovesNothing(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, _, actor := seedPending(t, repo)
	log := &stepLog{}

	err := dispatch(t, newDispatchHandler(repo, log, nil, nil), tID, "no-such-note", actor)

	require.ErrorIs(t, err, consignmentnote.ErrNotFound)
	require.NotContains(t, log.events, "order")
	require.NotContains(t, log.events, "stock")
}

// A docket the note would refuse is refused before the order or the stock are touched.
func TestMarkDispatchedHandler_ABadDocketIsRefusedBeforeAnyStepRuns(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	log := &stepLog{}

	err := newDispatchHandler(repo, log, nil, nil).Handle(t.Context(), command.MarkDispatchedCommand{
		TenantID: tID, ConsignmentNoteID: cnID, DocketNumber: "  ", TransitionedByMembership: actor,
	})

	require.ErrorIs(t, err, consignmentnote.ErrInvalid)
	require.Equal(t, []string{"begin", "rollback"}, log.events, "neither the order step nor the stock step ran")
	requireStatus(t, repo, tID, cnID, consignmentnote.StatusPending)
}

// An imported customer may have no address or pincode: goods do not leave for it. The refusal names
// the customer and the field (address first, then pincode), and nothing moves: the order and the stock
// steps are never asked and the note stays pending.
func TestDispatch_CustomerWithoutAddressOrPincode(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		facts command.AddressFacts
		field string
	}{
		{command.AddressFacts{Name: "City Medicos"}, "address"},
		{command.AddressFacts{Name: "City Medicos", HasPincode: true}, "address"},
		{command.AddressFacts{Name: "City Medicos", HasAddress: true}, "pincode"},
	} {
		repo := consignmentnotetest.NewFakeRepository()
		tID, cnID, actor := seedPending(t, repo)
		cn, err := repo.GetByID(t.Context(), tID, cnID)
		require.NoError(t, err)
		log := &stepLog{}
		var asked string
		h := command.NewMarkDispatchedHandler(fakeTenantUoW{log: log}, repo,
			fakeOrderStep{log: log}, fakeStockStep{log: log}, fakeAddress{log: log, facts: c.facts, asked: &asked}, fixedNow)

		err = dispatch(t, h, tID, cnID, actor)

		var m *completeness.MissingError
		require.ErrorAs(t, err, &m)
		require.Equal(t, completeness.MissingError{Kind: completeness.KindCustomer, RecordID: cn.CustomerLeadID().String(), RecordName: "City Medicos",
			Field: c.field, Action: completeness.ActionDispatch}, *m)
		require.Equal(t, cn.CustomerLeadID().String(), asked, "the note's customer is asked")
		require.Equal(t, []string{"begin", "rollback"}, log.events, "read inside the transaction; nothing else moved")
		requireStatus(t, repo, tID, cnID, consignmentnote.StatusPending)
	}
}
