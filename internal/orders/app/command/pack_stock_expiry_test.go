package command_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// fakeStockGuard answers the Inventory question "does this order hold stock past
// its printed expiry?" with a fixed answer.
type fakeStockGuard struct {
	expired bool
	err     error
	asked   int
	// noMRP is a held batch without a printed MRP (nil: every held batch has one).
	noMRP *command.HeldBatch
}

func (g *fakeStockGuard) HoldsExpiredStock(context.Context, tenant.ID, order.ID) (bool, error) {
	g.asked++
	return g.expired, g.err
}

// HeldBatchMissingForInvoice answers noMRP.
func (g *fakeStockGuard) HeldBatchMissingForInvoice(context.Context, tenant.ID, order.ID) (command.HeldBatch, bool, error) {
	if g.noMRP == nil {
		return command.HeldBatch{}, false, nil
	}
	return *g.noMRP, true, nil
}

// invoiceDeps are the invoice guards: stock (expiry and MRP) and the default parties (a registered
// company and a customer, both with their states).
func invoiceDeps(stock *fakeStockGuard) command.InvoiceOrderDeps {
	return command.InvoiceOrderDeps{Stock: stock, HeldGaps: stock, Parties: quotationtest.SupplyStates{}, Terms: terms30(), Events: &fakeEnqueuer{}}
}

// fakeTerms is the company's credit terms and business-day offset, fixed.
type fakeTerms struct {
	days, offset int
	bounceCharge int64
	advance      commercepolicy.Payment
}

func (f fakeTerms) AdvanceRules(context.Context, tenant.ID) (commercepolicy.Payment, error) {
	return f.advance, nil
}

func (f fakeTerms) InvoiceTerms(context.Context, tenant.ID) (int, int, error) {
	return f.days, f.offset, nil
}

// ChequeBounceCharge is the company's payment.cheque_bounce_charge_paise, fixed.
func (f fakeTerms) ChequeBounceCharge(context.Context, tenant.ID) (int64, error) {
	return f.bounceCharge, nil
}

// terms30 is the default company: 30 days, a UTC business day.
func terms30() fakeTerms { return fakeTerms{days: 30} }

// stockFresh is the guard that finds nothing expired, for tests that are not about expiry.
func stockFresh() *fakeStockGuard { return &fakeStockGuard{} }

// An order that holds stock past its printed expiry is never packed: expired stock is
// never sold, and the pack is what starts the invoice and the consignment note.
// The order stays confirmed (so it can be cancelled) and nothing is published.
func TestPackOrder_RefusesAnOrderHoldingExpiredStock(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor := confirmedOrder(t)
	enq := &fakeEnqueuer{}
	guard := &fakeStockGuard{expired: true}

	err := command.NewPackOrderHandler(fakeUoW{}, orders, enq, guard, now).Handle(t.Context(), command.PackOrderCommand{
		TenantID: tid, OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500, PackedByMembership: actor,
	})

	require.ErrorIs(t, err, order.ErrStockExpired)
	require.Equal(t, 1, guard.asked)
	got, gerr := orders.GetByID(t.Context(), tid, orderID)
	require.NoError(t, gerr)
	require.Equal(t, order.StateConfirmed, got.State(), "a refused pack must not move the order")
	require.False(t, hasEvent(enq.events, integrationevents.TopicOrderPackedV1), "nothing may be published")
}

// Task 3 review M1: a pack by LeadKart's operator person names them on orders.order_packed.v1 (beside the session's
// synthetic membership), so the auto-invoice issues the invoice by the real author.
func TestPackOrder_NamesTheOperatorPerson(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor := confirmedOrder(t)
	enq := &fakeEnqueuer{}
	operator := uuid.NewString()

	require.NoError(t, command.NewPackOrderHandler(fakeUoW{}, orders, enq, stockFresh(), now).Handle(t.Context(), command.PackOrderCommand{
		TenantID: tid, OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500, PackedByMembership: actor,
		PackedByOperatorPersonID: operator,
	}))
	var packed []integrationevents.OrderPackedV1
	for _, e := range enq.events {
		if p, ok := e.(integrationevents.OrderPackedV1); ok {
			packed = append(packed, p)
		}
	}
	require.Len(t, packed, 1)
	require.Equal(t, operator, packed[0].PackedByOperatorPersonID)
	require.Equal(t, actor.String(), packed[0].PackedByMembershipID)
}

// A guard that cannot answer is not "fresh": the pack fails rather than ship blind.
func TestPackOrder_FailsWhenTheStockGuardCannotAnswer(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor := confirmedOrder(t)
	enq := &fakeEnqueuer{}
	boom := errors.New("inventory down")

	err := command.NewPackOrderHandler(fakeUoW{}, orders, enq, &fakeStockGuard{err: boom}, now).Handle(t.Context(), command.PackOrderCommand{
		TenantID: tid, OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500, PackedByMembership: actor,
	})

	require.ErrorIs(t, err, boom)
	got, gerr := orders.GetByID(t.Context(), tid, orderID)
	require.NoError(t, gerr)
	require.Equal(t, order.StateConfirmed, got.State())
	require.False(t, hasEvent(enq.events, integrationevents.TopicOrderPackedV1))
}

// Task 8 review minor 2 (controller ruling): packing an order that is already packed is idempotent. The order does not
// move, so no new fact is published: Dispatch's note keeps the pack it serves (a second order_packed with a new moment
// would refresh it as a newer pack).
func TestPackOrder_ASecondPackOfAPackedOrderPublishesNothing(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor := confirmedOrder(t)
	enq := &fakeEnqueuer{}
	h := command.NewPackOrderHandler(fakeUoW{}, orders, enq, stockFresh(), now)
	cmd := command.PackOrderCommand{TenantID: tid, OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500, PackedByMembership: actor}
	require.NoError(t, h.Handle(t.Context(), cmd))
	require.Len(t, enq.events, 1)
	first, err := orders.GetByID(t.Context(), tid, orderID)
	require.NoError(t, err)
	packedAt := *first.PackedAt()

	cmd.CarrierName = "Delhivery"
	require.NoError(t, h.Handle(t.Context(), cmd), "a second pack answers as the first")
	require.Len(t, enq.events, 1, "the second pack publishes no order_packed")
	got, err := orders.GetByID(t.Context(), tid, orderID)
	require.NoError(t, err)
	require.Equal(t, order.StatePacked, got.State())
	require.Equal(t, packedAt, *got.PackedAt(), "the first pack's moment is kept")
}
