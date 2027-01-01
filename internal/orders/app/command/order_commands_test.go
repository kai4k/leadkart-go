package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/drugschedule"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/parcel"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount/customeraccounttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customerlicence"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// packedOrder is a packed order (the step before its invoice) and its customer lead.
func packedOrder(t *testing.T) (*ordertest.FakeRepository, tenancy.ID, order.ID, memberid.ID, string) {
	t.Helper()
	orders, tid, orderID, actor := confirmedOrder(t)
	require.NoError(t, command.NewPackOrderHandler(fakeUoW{}, orders, &fakeEnqueuer{}, stockFresh(), now).Handle(t.Context(), command.PackOrderCommand{
		TenantID: tid, OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500, PackedByMembership: actor,
	}))
	o, err := orders.GetByID(t.Context(), tid, orderID)
	require.NoError(t, err)
	return orders, tid, orderID, actor, string(o.CustomerLeadID())
}

// issueWith issues the invoice of a packed order against parties and stock, and asserts that a refusal
// stores no invoice and leaves the order packed.
func issueWith(t *testing.T, parties quotationtest.SupplyStates, stock *fakeStockGuard) (tenancy.ID, string, error) {
	t.Helper()
	orders, tid, orderID, actor, lead := packedOrder(t)
	invoices := invoicetest.NewFakeRepository()
	deps := invoiceDeps(stock, orders)
	deps.Parties = parties
	_, err := command.NewInvoiceOrderHandler(fakeUoW{}, orders, invoices, invoicenumbertest.NewFakeAllocator(), deps, now, invID).
		Handle(t.Context(), command.InvoiceOrderCommand{TenantID: tid, OrderID: orderID, IssuedByMembership: actor, Author: invoice.Issuer{MembershipID: actor}})
	if err != nil {
		got, gerr := orders.GetByID(t.Context(), tid, orderID)
		require.NoError(t, gerr)
		require.Equal(t, order.StatePacked, got.State(), "the order stays packed")
		_, ierr := invoices.GetByOrderID(t.Context(), tid, orderID)
		require.Error(t, ierr, "no invoice may exist")
	}
	return tid, lead, err
}

// An unregistered company may not collect GST: no invoice until it records its GSTIN.
func TestIssueInvoice_CompanyWithoutGSTIN(t *testing.T) {
	t.Parallel()
	tid, _, err := issueWith(t, quotationtest.SupplyStates{NoGSTIN: true, NoCompanyState: true, NoCustomerState: true}, stockFresh())
	requireMissing(t, completeness.MissingError{Kind: completeness.KindCompany, RecordID: tid.String(), RecordName: quotationtest.CompanyName,
		Field: "gstin", Action: completeness.ActionInvoicing}, err)
}

// The place of supply is the buyer's recorded state, as it is when the invoice is issued.
func TestIssueInvoice_BuyerWithoutState(t *testing.T) {
	t.Parallel()
	_, lead, err := issueWith(t, quotationtest.SupplyStates{NoCustomerState: true}, &fakeStockGuard{noMRP: &command.HeldBatch{ID: "b1", Number: "NB24", Field: "mrp"}})
	requireMissing(t, completeness.MissingError{Kind: completeness.KindCustomer, RecordID: lead, RecordName: quotationtest.CustomerName,
		Field: "state_code", Action: completeness.ActionInvoicing}, err)
}

// Ruling 9: a batch the order holds without a printed MRP is never invoiced (the invoice prints the MRP
// and the sale rate is checked against it); it is named, before an expiry problem.
func TestAllocate_BatchWithoutMRP(t *testing.T) {
	t.Parallel()
	stock := &fakeStockGuard{noMRP: &command.HeldBatch{ID: "b1", Number: "NB24", Field: "mrp"}, expired: true}
	_, _, err := issueWith(t, quotationtest.SupplyStates{}, stock)
	requireMissing(t, completeness.MissingError{Kind: completeness.KindBatch, RecordID: "b1", RecordName: "NB24",
		Field: "mrp", Action: completeness.ActionInvoicing}, err)
	require.Zero(t, stock.asked, "the MRP is checked before the expiry")
}

// An invoice issued on 1 April at 00:10 IST (still 31 March in UTC) is numbered in the new financial
// year's series: the handler hands the allocator the instant, and the year is the company's business
// day's (S05 / Q4).
func TestInvoiceOrder_NumbersInTheFinancialYearOfTheISTBusinessDay(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor := confirmedOrder(t)
	require.NoError(t, command.NewPackOrderHandler(fakeUoW{}, orders, &fakeEnqueuer{}, stockFresh(), now).Handle(t.Context(), command.PackOrderCommand{
		TenantID: tid, OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500, PackedByMembership: actor,
	}))
	firstMinutesOfApril := func() time.Time { return time.Date(2027, time.March, 31, 18, 40, 0, 0, time.UTC) }
	h := command.NewInvoiceOrderHandler(fakeUoW{}, orders, invoicetest.NewFakeRepository(), invoicenumbertest.NewFakeAllocator(),
		invoiceDeps(stockFresh(), orders), firstMinutesOfApril, invID)

	res, err := h.Handle(t.Context(), command.InvoiceOrderCommand{TenantID: tid, OrderID: orderID, IssuedByMembership: actor, Author: invoice.Issuer{MembershipID: actor}})

	require.NoError(t, err)
	require.Equal(t, "INV/27-28/00001", res.NumberDisplay)
}

// Review G2c B1: the expiry guard at the pack is not enough, because the invoice is issued
// by an event that can arrive after the printed month ends. Whatever route reaches the
// invoice (auto-invoice, the manual route, the consignment saga's ensure-invoiced), no tax
// invoice is issued on stock that is past its printed expiry; the order stays packed.
func TestInvoiceOrder_RefusesAnOrderHoldingExpiredStockHoweverLateItIsAsked(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor := confirmedOrder(t)
	require.NoError(t, command.NewPackOrderHandler(fakeUoW{}, orders, &fakeEnqueuer{}, stockFresh(), now).Handle(t.Context(), command.PackOrderCommand{
		TenantID: tid, OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500, PackedByMembership: actor,
	}))
	invoices := invoicetest.NewFakeRepository()
	guard := &fakeStockGuard{expired: true} // the printed month ended after the pack
	h := command.NewInvoiceOrderHandler(fakeUoW{}, orders, invoices, invoicenumbertest.NewFakeAllocator(), invoiceDeps(guard, orders), now, invID)

	_, err := h.Handle(t.Context(), command.InvoiceOrderCommand{TenantID: tid, OrderID: orderID, IssuedByMembership: actor, Author: invoice.Issuer{MembershipID: actor}})

	require.ErrorIs(t, err, order.ErrStockExpired)
	require.Equal(t, 1, guard.asked)
	got, gerr := orders.GetByID(t.Context(), tid, orderID)
	require.NoError(t, gerr)
	require.Equal(t, order.StatePacked, got.State(), "the order stays packed, so it can still be cancelled")
	_, ierr := invoices.GetByOrderID(t.Context(), tid, orderID)
	require.Error(t, ierr, "no invoice may exist")
}

// A guard that cannot answer is not "fresh": no invoice is issued blind.
func TestInvoiceOrder_FailsWhenTheStockGuardCannotAnswer(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor := confirmedOrder(t)
	require.NoError(t, command.NewPackOrderHandler(fakeUoW{}, orders, &fakeEnqueuer{}, stockFresh(), now).Handle(t.Context(), command.PackOrderCommand{
		TenantID: tid, OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500, PackedByMembership: actor,
	}))
	boom := errors.New("inventory down")
	h := command.NewInvoiceOrderHandler(fakeUoW{}, orders, invoicetest.NewFakeRepository(), invoicenumbertest.NewFakeAllocator(), invoiceDeps(&fakeStockGuard{err: boom}, orders), now, invID)

	_, err := h.Handle(t.Context(), command.InvoiceOrderCommand{TenantID: tid, OrderID: orderID, IssuedByMembership: actor, Author: invoice.Issuer{MembershipID: actor}})

	require.ErrorIs(t, err, boom)
	got, gerr := orders.GetByID(t.Context(), tid, orderID)
	require.NoError(t, gerr)
	require.Equal(t, order.StatePacked, got.State())
}

// fakeStockGuard answers the Inventory question "does this order hold stock past
// its printed expiry?" with a fixed answer.
type fakeStockGuard struct {
	expired bool
	err     error
	asked   int
	// noMRP is a held batch without a printed MRP (nil: every held batch has one).
	noMRP *command.HeldBatch
}

func (g *fakeStockGuard) HoldsUnsellableStock(context.Context, tenancy.ID, order.ID) (bool, error) {
	g.asked++
	return g.expired, g.err
}

// HeldBatchMissingForInvoice answers noMRP.
func (g *fakeStockGuard) HeldBatchMissingForInvoice(context.Context, tenancy.ID, order.ID) (command.HeldBatch, bool, error) {
	if g.noMRP == nil {
		return command.HeldBatch{}, false, nil
	}
	return *g.noMRP, true, nil
}

// invoiceDeps are the invoice guards: stock (expiry and MRP) and the default parties (a registered
// company and a customer, both with their states).
func invoiceDeps(stock *fakeStockGuard, orders order.Repository) command.InvoiceOrderDeps {
	return command.InvoiceOrderDeps{Stock: stock, HeldGaps: stock, Parties: quotationtest.SupplyStates{}, Terms: terms30(), Events: &fakeEnqueuer{},
		Blocks: invoicetest.Parties{}, Batches: invoicetest.Batches{Orders: orders}}
}

// fakeTerms is the company's credit terms and business-day offset, fixed.
type fakeTerms struct {
	days, offset int
	bounceCharge int64
	advance      commercepolicy.Payment
}

func (f fakeTerms) AdvanceRules(context.Context, tenancy.ID) (commercepolicy.Payment, error) {
	return f.advance, nil
}

func (f fakeTerms) InvoiceTerms(context.Context, tenancy.ID) (int, int, error) {
	return f.days, f.offset, nil
}

// ChequeBounceCharge is the company's payment.cheque_bounce_charge_paise, fixed.
func (f fakeTerms) ChequeBounceCharge(context.Context, tenancy.ID) (int64, error) {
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
	o, err := orders.GetByID(t.Context(), tid, orderID)
	require.NoError(t, err)
	// Dispatch stores the customer lead on the consignment note (RG2-I2)
	require.Equal(t, o.CustomerLeadID().String(), packed[0].CustomerLeadID)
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

// confirmedOrder drives quote → approve → token → confirm and returns the
// repo + ids, so a test can then try to pack.
func confirmedOrder(t *testing.T) (*ordertest.FakeRepository, tenancy.ID, order.ID, memberid.ID) {
	t.Helper()
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	ctx := t.Context()
	quotes := quotationtest.NewFakeRepository()
	orders := ordertest.NewFakeRepository()
	enq := &fakeEnqueuer{}
	uow := fakeUoW{}

	numbers := documentnumbertest.NewFakeAllocator()
	quoteID, err := newCreateQuote(quotes, numbers).Handle(ctx, command.CreateQuotationCommand{
		TenantID: tid, CustomerLeadID: uuid.NewString(),
		Items: []command.QuotationLine{sampleItem()}, CreatedByMembershipID: actor,
	})
	require.NoError(t, err)
	appr, err := newApproveQuote(quotes, orders, numbers).Handle(ctx, command.ApproveQuotationCommand{
		TenantID: tid, QuotationID: quoteID, ApprovedByMembership: actor,
	})
	require.NoError(t, err)
	takeToken(t, orders, tid, appr.OrderID, actor)
	_, err = confirmWithoutCredit(uow, orders, enq).Handle(ctx, command.ConfirmOrderCommand{
		TenantID: tid, OrderID: appr.OrderID, ConfirmedByMembership: actor,
	})
	require.NoError(t, err)
	o, err := orders.GetByID(ctx, tid, appr.OrderID)
	require.NoError(t, err)
	ordertest.Held(o, now())
	return orders, tid, appr.OrderID, actor
}

// A pack the consignment note's rules would refuse (common/parcel owns them) is refused before any state change, so the
// order never jams in packed with a subscriber that cannot succeed.
func TestPackOrder_RefusesWhatDispatchWouldRefuse(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor := confirmedOrder(t)
	enq := &fakeEnqueuer{}

	err := command.NewPackOrderHandler(fakeUoW{}, orders, enq, stockFresh(), now).Handle(t.Context(), command.PackOrderCommand{
		TenantID: tid, OrderID: orderID, CarrierName: "  ", BoxCount: 2, WeightGrams: 1500, PackedByMembership: actor,
	})

	var pe *parcel.Error
	require.ErrorAs(t, err, &pe)
	require.Equal(t, parcel.CodeCarrierRequired, pe.Code)
	got, gerr := orders.GetByID(t.Context(), tid, orderID)
	require.NoError(t, gerr)
	require.Equal(t, order.StateConfirmed, got.State(), "a refused pack must not move the order")
	require.False(t, hasEvent(enq.events, integrationevents.TopicOrderPackedV1), "nothing may be published")
}

// The pack rules and the event's PackedAtUTC come from ONE clock reading: a
// delivery date valid at the check can never already be past at the PackedAtUTC
// Dispatch judges the consignment note at.
func TestPackOrder_JudgesAndStampsWithOneClockReading(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor := confirmedOrder(t)
	enq := &fakeEnqueuer{}
	tick := now()
	clock := func() time.Time { tick = tick.Add(time.Second); return tick } // every reading is later
	eta := tick.Add(1500 * time.Millisecond)                                // future at the 1st reading, past at the 2nd

	err := command.NewPackOrderHandler(fakeUoW{}, orders, enq, stockFresh(), clock).Handle(t.Context(), command.PackOrderCommand{
		TenantID: tid, OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500,
		ExpectedDeliveryAt: &eta, PackedByMembership: actor,
	})
	require.NoError(t, err)
	var packed integrationevents.OrderPackedV1
	for _, e := range enq.events {
		if p, ok := e.(integrationevents.OrderPackedV1); ok {
			packed = p
		}
	}
	require.False(t, packed.PackedAtUTC.IsZero(), "the packed event must be published")
	require.NoError(t, parcel.Validate(parcel.Details{
		CarrierName: packed.CarrierName, BoxCount: packed.BoxCount, WeightGrams: packed.WeightGrams,
		ExpectedDeliveryAt: packed.ExpectedDeliveryAtUTC,
	}, packed.PackedAtUTC), "what Orders accepted must be valid at the PackedAtUTC Dispatch judges it at")
}

// The invoice's due date is the business date plus the credit terms, written once on the invoice.
func TestIssueInvoice_DueOnIsTheBusinessDatePlusTheTerms(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor, _ := packedOrder(t)
	invoices := invoicetest.NewFakeRepository()
	res, err := command.NewInvoiceOrderHandler(fakeUoW{}, orders, invoices, invoicenumbertest.NewFakeAllocator(), invoiceDeps(stockFresh(), orders), now, invID).
		Handle(t.Context(), command.InvoiceOrderCommand{TenantID: tid, OrderID: orderID, IssuedByMembership: actor, Author: invoice.Issuer{MembershipID: actor}})
	require.NoError(t, err)
	require.Equal(t, "INV/26-27/00001", res.NumberDisplay)
	issued, err := invoices.GetByID(t.Context(), tid, res.InvoiceID)
	require.NoError(t, err)
	require.Equal(t, 30, issued.TermsDays())
	require.Equal(t, now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 30), issued.DueOn())
}

// expiresOnLock ends the printed month while the invoice waits for the order's lock.
type expiresOnLock struct {
	order.Repository
	guard *fakeStockGuard
}

func (r expiresOnLock) UpdateByID(ctx context.Context, tid tenancy.ID, id order.ID, mutate func(*order.Order) (bool, error)) error {
	r.guard.expired = true
	return r.Repository.UpdateByID(ctx, tid, id, mutate)
}

// Review G2d B2: the expiry check and the invoice commit are one decision, taken under the lock.
func TestInvoiceOrder_JudgesExpiryAfterTheOrderLock(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor := confirmedOrder(t)
	require.NoError(t, command.NewPackOrderHandler(fakeUoW{}, orders, &fakeEnqueuer{}, stockFresh(), now).Handle(t.Context(), command.PackOrderCommand{
		TenantID: tid, OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500, PackedByMembership: actor,
	}))
	guard := &fakeStockGuard{}
	h := command.NewInvoiceOrderHandler(fakeUoW{}, expiresOnLock{orders, guard}, invoicetest.NewFakeRepository(), invoicenumbertest.NewFakeAllocator(), invoiceDeps(guard, orders), now, invID)
	_, err := h.Handle(t.Context(), command.InvoiceOrderCommand{TenantID: tid, OrderID: orderID, IssuedByMembership: actor, Author: invoice.Issuer{MembershipID: actor}})
	require.ErrorIs(t, err, order.ErrStockExpired)
}

type unlicensed struct{ command.CustomerStandingReader }

func (unlicensed) Licences(context.Context, tenancy.ID, string) ([]customerlicence.Licence, error) {
	return nil, nil
}

type brokenCatalog struct{}

func (brokenCatalog) CatalogPrices(context.Context, tenancy.ID, []string) (map[string]quotation.CatalogPrice, error) {
	return nil, errors.New("inventory down")
}

// The rig's line was quoted with no schedule: the product as it is now decides, and one that cannot be read refuses.
func TestConfirmOrder_JudgesTheLicenceOnTheProductAsItIsNow(t *testing.T) {
	t.Parallel()
	h1, x := quotationtest.NewFakeCatalog(), quotationtest.NewFakeCatalog()
	unknown := quotationtest.NewFakeCatalog()
	unknown.Strict = true
	for name, c := range map[string]struct {
		products command.CatalogReader
		want     error
	}{
		"reclassified to H1": {h1, customerlicence.ErrMissing},
		"reclassified to X":  {x, customerlicence.ErrMissing},
		"not in the master":  {unknown, customerlicence.ErrMissing},
		"unreadable":         {brokenCatalog{}, nil},
		"unscheduled":        {quotationtest.NewFakeCatalog(), nil},
	} {
		r := newTokenRig(t)
		id := r.order(t).ConfirmedItems()[0].ProductID
		p := quotationtest.DefaultPrice(id)
		p.Schedule = drugschedule.ScheduleH1
		h1.Prices[id] = p
		p.Schedule = drugschedule.ScheduleX
		x.Prices[id] = p
		h := command.NewConfirmOrderHandler(fakeUoW{}, r.orders, quotationtest.NewFakeRepository(), paymenttest.NewFakeRepository(), r.receipts,
			liveTokens{}, &fakeEnqueuer{}, customeraccounttest.NewFakeRepository(), customeraccounttest.NewFakeExposure(), creditOff(), now, uuid.NewString).
			WithLicenceGate(unlicensed{}, quotationtest.Policy{}, c.products)

		_, err := h.Handle(t.Context(), command.ConfirmOrderCommand{TenantID: r.tid, OrderID: r.orderID, ConfirmedByMembership: r.by})
		switch {
		case name == "unscheduled":
			require.NoError(t, err, name)
			continue
		case c.want == nil:
			require.ErrorContains(t, err, "inventory down", name)
		default:
			require.ErrorIs(t, err, c.want, name)
		}
		require.Equal(t, order.StateQuotationApproved, r.order(t).State(), name)
	}
}

// An order holding stock that may no longer be sold asks Inventory for other batches under a new request.
func TestRetryReservation_ReplacesUnsellableStock(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor := confirmedOrder(t)
	next := uuid.NewString()
	h := command.NewRetryReservationHandler(orders, func() string { return next }, &fakeStockGuard{expired: true}, now)

	require.NoError(t, h.Handle(t.Context(), command.RetryReservationCommand{TenantID: tid, OrderID: orderID, By: actor}))

	got, err := orders.GetByID(t.Context(), tid, orderID)
	require.NoError(t, err)
	require.Equal(t, order.StockAwaiting, got.StockState())
	require.Equal(t, next, got.ReservationRequestID())
}
