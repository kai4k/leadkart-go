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
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval/approvaltest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote/creditnotetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

func quoteCommand(tid tenancy.ID, actor memberid.ID) command.CreateQuotationCommand {
	return command.CreateQuotationCommand{
		TenantID: tid, CustomerLeadID: uuid.NewString(),
		Items: []command.QuotationLine{sampleItem()}, CreatedByMembershipID: actor,
	}
}

// LB-8: quotations and sales orders are numbered in their own sequences, one step at a time.
func TestDocumentNumbers_QuotationsAndOrdersCountSeparately(t *testing.T) {
	t.Parallel()
	tid, actor := tenancy.ID(uuid.NewString()), memberid.ID(uuid.NewString())
	quotes, orders := quotationtest.NewFakeRepository(), ordertest.NewFakeRepository()
	numbers := documentnumbertest.NewFakeAllocator()
	create := newCreateQuote(quotes, numbers)
	approve := newApproveQuote(quotes, orders, numbers)

	first, err := create.Handle(t.Context(), quoteCommand(tid, actor))
	require.NoError(t, err)
	second, err := create.Handle(t.Context(), quoteCommand(tid, actor))
	require.NoError(t, err)
	res, err := approve.Handle(t.Context(), command.ApproveQuotationCommand{TenantID: tid, QuotationID: second, ApprovedByMembership: actor})
	require.NoError(t, err)

	q1, _ := quotes.GetByID(t.Context(), tid, first)
	q2, _ := quotes.GetByID(t.Context(), tid, second)
	o, _ := orders.GetByID(t.Context(), tid, res.OrderID)
	require.EqualValues(t, 1, q1.NumberSeq())
	require.EqualValues(t, 2, q2.NumberSeq())
	require.EqualValues(t, 1, o.NumberSeq(), "the first sales order is SO-0001 whatever number its quotation had")
}

func TestDocumentNumbers_AFailedAllocationStoresNothing(t *testing.T) {
	t.Parallel()
	quotes := quotationtest.NewFakeRepository()
	numbers := documentnumbertest.NewFakeAllocator()
	numbers.Err = errors.New("sequence unavailable")
	create := newCreateQuote(quotes, numbers)
	_, err := create.Handle(t.Context(), quoteCommand(tenancy.ID(uuid.NewString()), memberid.ID(uuid.NewString())))
	require.ErrorIs(t, err, numbers.Err)
	require.Empty(t, quotes.Store)
}

// fakeUoW runs the closure directly — the fake repos need no real tx.
type fakeUoW struct{}

func (fakeUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	return fn(ctx)
}

// fakeEnqueuer records enqueued integration events.
type fakeEnqueuer struct{ events []integrationevents.Event }

func (f *fakeEnqueuer) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	f.events = append(f.events, evs...)
	return nil
}

func now() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) }

func qID() quotation.ID   { return quotation.ID(uuid.NewString()) }
func oID() order.ID       { return order.ID(uuid.NewString()) }
func invID() invoice.ID   { return invoice.ID(uuid.NewString()) }
func cnID() creditnote.ID { return creditnote.ID(uuid.NewString()) }
func payID() payment.ID   { return payment.ID(uuid.NewString()) }

// sampleItem is a line the fake catalogue prices at quotationtest.DefaultPrice (MRP ₹100, list ₹90,
// GST 5%, HSN 30049099): ten units, no discount.
func sampleItem() command.QuotationLine {
	return command.QuotationLine{ProductID: uuid.NewString(), Quantity: 10}
}

// newCreateQuote is the create handler over the fake catalogue, the default policy and a customer
// standard of 30 days.
func newCreateQuote(quotes quotation.Repository, numbers documentnumber.Allocator) command.CreateQuotationHandler {
	return command.NewCreateQuotationHandler(fakeUoW{}, quotes, numbers, quotationtest.NewFakeCatalog(), quotationtest.Policy{}, quotationtest.SupplyStates{}, std30(), now, qID)
}

// newApproveQuote is the conversion handler with no approval requests, the default policy and
// every customer lead unassigned (the order is credited to its creator).
func newApproveQuote(quotes quotation.Repository, orders order.Repository, numbers documentnumber.Allocator) command.ApproveQuotationHandler {
	return newApproveQuoteSelling(quotes, orders, numbers, noSellers)
}

// newApproveQuoteSelling is newApproveQuote with the given seller resolver.
func newApproveQuoteSelling(quotes quotation.Repository, orders order.Repository, numbers documentnumber.Allocator, sellers command.SellerResolver) command.ApproveQuotationHandler {
	return command.NewApproveQuotationHandler(fakeUoW{}, quotes, orders, approvaltest.NewFakeRepository(), numbers, quotationtest.Policy{}, sellers, now, oID)
}

func TestMintCreditNote_PublishesCreditNoteIssued(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	notes := creditnotetest.NewFakeRepository()
	invoices := invoicetest.NewFakeRepository()
	orders := ordertest.NewFakeRepository()
	alloc := invoicenumbertest.NewFakeAllocator()
	inv := seedInvoice(t, invoices, orders, alloc, tid, 100800)
	events := &fakeEnqueuer{}
	mint := command.NewMintCreditNoteHandler(fakeUoW{}, &fakeMoneyLock{}, orders, command.MintCreditNoteDeps{
		Events: events, CreditNotes: notes, Invoices: invoices, Allocator: alloc, Now: now, NewCreditNoteID: cnID,
	})
	actor := memberid.ID(uuid.NewString())
	cmd := command.MintCreditNoteCommand{
		TenantID: tid, InvoiceID: inv.ID(), Kind: "credit_note", Reason: "return",
		Lines: []creditnote.LineRequest{{Line: 0, TaxablePaise: 500}}, IssuedByMembership: actor,
	}
	res, err := mint.Handle(t.Context(), cmd)
	require.NoError(t, err)

	require.Len(t, events.events, 1)
	ev, ok := events.events[0].(integrationevents.CreditNoteIssuedV1)
	require.True(t, ok)
	require.Equal(t, tid.String(), ev.TenantIDClaim.String())
	require.Equal(t, res.CreditNoteID.String(), ev.CreditNoteID)
	require.Equal(t, inv.ID().String(), ev.InvoiceID)
	require.Equal(t, inv.OrderID().String(), ev.OrderID)
	require.Equal(t, inv.Buyer().LeadID, ev.CustomerLeadID)
	require.Equal(t, res.NumberDisplay, ev.Number)
	require.Equal(t, "credit_note", ev.Kind)
	note := notes.Store[res.CreditNoteID]
	require.Equal(t, note.AmountPaise(), ev.AmountPaise)
	require.Equal(t, quotation.Tax{CGST: ev.CGSTPaise, SGST: ev.SGSTPaise, IGST: ev.IGSTPaise}, note.Tax())
	require.Len(t, ev.Lines, 1)
	require.EqualValues(t, 500, ev.Lines[0].TaxableValuePaise)
	require.Equal(t, actor.String(), ev.IssuedByMembershipID)
	require.Empty(t, ev.IssuedByOperatorPersonID)

	// LeadKart staff: the event names the operator's person and no membership
	cmd.IssuedByOperatorPersonID = uuid.NewString()
	_, err = mint.Handle(t.Context(), cmd)
	require.NoError(t, err)
	ev, ok = events.events[1].(integrationevents.CreditNoteIssuedV1)
	require.True(t, ok)
	require.Equal(t, cmd.IssuedByOperatorPersonID, ev.IssuedByOperatorPersonID)
	require.Empty(t, ev.IssuedByMembershipID)
}

func hasEvent(evs []integrationevents.Event, topic string) bool {
	for _, e := range evs {
		if e.Topic() == topic {
			return true
		}
	}
	return false
}

// WithinTenantTx runs the closure directly: the fake repositories need no real tx.
func (fakeUoW) WithinTenantTx(ctx context.Context, _ tenancy.ID, fn func(context.Context) error) error {
	return fn(ctx)
}

// PUR-I26: a quotation is taxed between the company's state and the customer lead's (read when each
// revision is made), the HSN comes from the product master, and the order and its invoice carry the
// approved revision's basis and figures unchanged, whatever the lead or the company says later.
func TestSalesGST_PlaceOfSupplyIsReadAtQuotationAndFrozenOnOrderAndInvoice(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	ctx := t.Context()
	lead := uuid.NewString()
	product := uuid.NewString()

	catalog := quotationtest.NewFakeCatalog()
	price := quotationtest.DefaultPrice(product) // list ₹90, 5%
	price.HSN = "30049099"
	catalog.Prices[product] = price
	policy := quotationtest.Policy{Set: func(p *commercepolicy.Policy) { p.Invoice.RoundOff = commercepolicy.RoundOffNearestRupee }}
	states := quotationtest.SupplyStates{Company: "29", ByLead: map[string]string{lead: "27"}}

	quotes, orders, numbers := quotationtest.NewFakeRepository(), ordertest.NewFakeRepository(), documentnumbertest.NewFakeAllocator()
	create := command.NewCreateQuotationHandler(fakeUoW{}, quotes, numbers, catalog, policy, states, std30(), now, qID)
	qid, err := create.Handle(ctx, command.CreateQuotationCommand{
		TenantID: tid, CustomerLeadID: lead, CreatedByMembershipID: actor,
		// 3 x 90.00 = 270.00 at 5%, between states: IGST 13.50, total 283.50 -> 284.00 (round-off +0.50)
		Items: []command.QuotationLine{{ProductID: product, Quantity: 3}},
	})
	require.NoError(t, err)
	q, err := quotes.GetByID(ctx, tid, qid)
	require.NoError(t, err)
	rev := q.CurrentRevision()
	require.Equal(t, quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "27", RoundOff: true}, rev.TaxBasis)
	require.Equal(t, "30049099", rev.Items[0].HSN)
	want := quotation.Totals{SubtotalPaise: 27000, Tax: quotation.Tax{IGST: 1350}, RoundOffPaise: 50, GrandTotalPaise: 28400}
	got, err := rev.Totals(gsttax.Sales{})
	require.NoError(t, err)
	require.Equal(t, want, got)

	// a revision reads the states again: the lead's state was corrected to the company's own
	states.ByLead[lead] = "29"
	revise := command.NewReviseQuotationHandler(fakeUoW{}, quotes, approvaltest.NewFakeRepository(), catalog, policy, states, std30(), now)
	require.NoError(t, revise.Handle(ctx, command.ReviseQuotationCommand{
		TenantID: tid, QuotationID: qid, CustomerLeadID: lead, RevisedByMembership: actor,
		Items: []command.QuotationLine{{ProductID: product, Quantity: 3}},
	}))
	q, err = quotes.GetByID(ctx, tid, qid)
	require.NoError(t, err)
	within := quotation.Totals{SubtotalPaise: 27000, Tax: quotation.Tax{CGST: 675, SGST: 675}, RoundOffPaise: 50, GrandTotalPaise: 28400}
	got, err = q.CurrentRevision().Totals(gsttax.Sales{})
	require.NoError(t, err)
	require.Equal(t, within, got)

	// the order copies the approved revision; later changes of the lead do not move it
	states.ByLead[lead] = "07"
	appr, err := command.NewApproveQuotationHandler(fakeUoW{}, quotes, orders, approvaltest.NewFakeRepository(), numbers, policy, noSellers, now, oID).
		Handle(ctx, command.ApproveQuotationCommand{TenantID: tid, QuotationID: qid, ApprovedByMembership: actor})
	require.NoError(t, err)
	o, err := orders.GetByID(ctx, tid, appr.OrderID)
	require.NoError(t, err)
	require.Equal(t, "29", o.TaxBasis().PlaceOfSupply)
	require.Equal(t, within, o.Totals())

	// the invoice prints the order's figures by head
	require.NoError(t, orders.UpdateByID(ctx, tid, o.ID(), func(ord *order.Order) (bool, error) {
		for _, step := range []func() error{
			func() error { return ord.RecordToken(receiptToken(), actor, now()) },
			func() error {
				return ord.Confirm(order.ConfirmInput{Actor: actor, Now: now(), ReservationRequestID: uuid.NewString()})
			},
			func() error { return ordertest.Pack(ord, actor, now()) },
		} {
			if err := step(); err != nil {
				return false, err
			}
		}
		return true, nil
	}))
	invoices := invoicetest.NewFakeRepository()
	res, err := command.NewInvoiceOrderHandler(fakeUoW{}, orders, invoices, invoicenumbertest.NewFakeAllocator(), invoiceDeps(stockFresh(), orders), now, invID).
		Handle(ctx, command.InvoiceOrderCommand{TenantID: tid, OrderID: o.ID(), IssuedByMembership: actor, Author: invoice.Issuer{MembershipID: actor}})
	require.NoError(t, err)
	inv, err := invoices.GetByOrderID(ctx, tid, o.ID())
	require.NoError(t, err)
	require.Equal(t, res.InvoiceID, inv.ID())
	require.Equal(t, within, inv.Totals())
	require.Equal(t, o.TaxBasis(), inv.TaxBasis())
	// the invoice carries its per-HSN summary, adding up to its taxable value and tax
	require.Equal(t, []invoice.TaxLine{{HSNCode: "30049099", UQC: invoice.UQCPacks, Quantity: 3, GSTRateBps: 500, TaxableValuePaise: 27000, CGSTPaise: 675, SGSTPaise: 675, TaxAmountPaise: 1350}},
		inv.TaxLines())
}

// GOR-M11: the revise command names the quotation's customer (the port's scope probe read it); the
// handler prices for it without reading the quotation again, and refuses a customer that is not the
// locked quotation's.
func TestReviseQuotation_TheCustomerIsTheQuotations(t *testing.T) {
	t.Parallel()
	product, lead := uuid.NewString(), uuid.NewString()
	catalog := quotationtest.NewFakeCatalog()
	catalog.Prices[product] = quotationtest.DefaultPrice(product)
	quotes := quotationtest.NewFakeRepository()
	tid, actor := tenancy.ID(uuid.NewString()), memberid.ID(uuid.NewString())
	lines := []command.QuotationLine{{ProductID: product, Quantity: 1}}
	qid, err := command.NewCreateQuotationHandler(fakeUoW{}, quotes, documentnumbertest.NewFakeAllocator(), catalog, quotationtest.Policy{}, quotationtest.SupplyStates{}, std30(), now, qID).
		Handle(t.Context(), command.CreateQuotationCommand{TenantID: tid, CustomerLeadID: lead, CreatedByMembershipID: actor, Items: lines})
	require.NoError(t, err)
	revise := command.NewReviseQuotationHandler(fakeUoW{}, quotes, approvaltest.NewFakeRepository(), catalog, quotationtest.Policy{}, quotationtest.SupplyStates{}, std30(), now)
	require.Error(t, revise.Handle(t.Context(), command.ReviseQuotationCommand{TenantID: tid, QuotationID: qid, CustomerLeadID: uuid.NewString(), RevisedByMembership: actor, Items: lines}))
	require.Error(t, revise.Handle(t.Context(), command.ReviseQuotationCommand{TenantID: tid, QuotationID: qid, RevisedByMembership: actor, Items: lines}))
	require.NoError(t, revise.Handle(t.Context(), command.ReviseQuotationCommand{TenantID: tid, QuotationID: qid, CustomerLeadID: lead, RevisedByMembership: actor, Items: lines}))
	q, err := quotes.GetByID(t.Context(), tid, qid)
	require.NoError(t, err)
	require.Len(t, q.Revisions(), 2)
}

// requireMissing asserts err is (or wraps) the missing-field problem want.
func requireMissing(t *testing.T, want completeness.MissingError, err error) {
	t.Helper()
	var m *completeness.MissingError
	require.ErrorAs(t, err, &m)
	require.Equal(t, want, *m)
}

// fakeSellers answers a customer lead's assignee from a lead -> member map; a lead not in it is
// unassigned.
type fakeSellers struct {
	assignee map[string]string
	err      error
}

func (f fakeSellers) AssigneeOf(_ context.Context, _ tenancy.ID, lead string) (string, bool, error) {
	a, ok := f.assignee[lead]
	return a, ok, f.err
}

// noSellers is the resolver of the tests that do not look at the credit: every lead unassigned,
// so the order is credited to its creator.
var noSellers = fakeSellers{}

// The owner's pick (sales-targets-design.md Q2): an order is credited to the customer lead's
// assignee at the moment it is created, never to whoever keyed it; an unassigned lead's order is
// the creator's; a resolver that cannot answer fails the approval rather than credit the wrong
// member.
func TestApproveQuotation_CreditsTheCustomersAssignee(t *testing.T) {
	t.Parallel()
	clerk, rep := memberid.ID(uuid.NewString()), uuid.NewString()
	assigned, unassigned := uuid.NewString(), uuid.NewString()
	tests := []struct {
		name    string
		lead    string
		sellers fakeSellers
		want    memberid.ID
		wantErr bool
	}{
		{"the rep the customer is assigned to, not the clerk who keyed it", assigned, fakeSellers{assignee: map[string]string{assigned: rep}}, memberid.ID(rep), false},
		{"an unassigned customer: the creator", unassigned, fakeSellers{assignee: map[string]string{assigned: rep}}, clerk, false},
		{"the assignment cannot be read: no order", assigned, fakeSellers{err: errors.New("down")}, "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tid := tenancy.ID(uuid.NewString())
			quotes, orders, numbers := quotationtest.NewFakeRepository(), ordertest.NewFakeRepository(), documentnumbertest.NewFakeAllocator()
			quoteID, err := newCreateQuote(quotes, numbers).Handle(t.Context(), command.CreateQuotationCommand{
				TenantID: tid, CustomerLeadID: tc.lead, Items: []command.QuotationLine{sampleItem()}, CreatedByMembershipID: clerk,
			})
			require.NoError(t, err)
			res, err := newApproveQuoteSelling(quotes, orders, numbers, tc.sellers).Handle(t.Context(), command.ApproveQuotationCommand{
				TenantID: tid, QuotationID: quoteID, ApprovedByMembership: clerk,
			})
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			o, err := orders.GetByID(t.Context(), tid, res.OrderID)
			require.NoError(t, err)
			require.Equal(t, tc.want, o.SellerMembershipID())
			require.Equal(t, clerk, o.CreatedByMembershipID(), "the creator is still the clerk")
		})
	}
}
