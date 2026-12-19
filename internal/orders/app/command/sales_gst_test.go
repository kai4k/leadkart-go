package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval/approvaltest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

// PUR-I26: a quotation is taxed between the company's state and the customer lead's (read when each
// revision is made), the HSN comes from the product master, and the order and its invoice carry the
// approved revision's basis and figures unchanged, whatever the lead or the company says later.
func TestSalesGST_PlaceOfSupplyIsReadAtQuotationAndFrozenOnOrderAndInvoice(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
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
	res, err := command.NewInvoiceOrderHandler(fakeUoW{}, orders, invoices, invoicenumbertest.NewFakeAllocator(), invoiceDeps(stockFresh()), now, invID).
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

// GOR-I1, GOR-I2: a customer whose state is not recorded, or a company without a GSTIN, is refused on
// create and on revise by name; nothing is stored and no supply is taxed within the state on a guess.
func TestSalesGST_NoStateNoGSTINNoQuotation(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		states quotationtest.SupplyStates
		want   completeness.MissingError
	}{
		"a customer without a state": {quotationtest.SupplyStates{NoCustomerState: true}, completeness.MissingError{Kind: "customer", RecordName: quotationtest.CustomerName, Field: "state_code", Action: "quoting", Path: "customer_lead_id"}},
		"a company without a GSTIN":  {quotationtest.SupplyStates{NoGSTIN: true}, completeness.MissingError{Kind: "company", RecordName: quotationtest.CompanyName, Field: "gstin", Action: "quoting"}},
	} {
		product, lead := uuid.NewString(), uuid.NewString()
		catalog := quotationtest.NewFakeCatalog()
		catalog.Prices[product] = quotationtest.DefaultPrice(product)
		quotes := quotationtest.NewFakeRepository()
		tid, actor := tenant.ID(uuid.NewString()), membership.ID(uuid.NewString())
		lines := []command.QuotationLine{{ProductID: product, Quantity: 1}}
		_, err := command.NewCreateQuotationHandler(fakeUoW{}, quotes, documentnumbertest.NewFakeAllocator(), catalog, quotationtest.Policy{}, tc.states, std30(), now, qID).
			Handle(t.Context(), command.CreateQuotationCommand{TenantID: tid, CustomerLeadID: lead, CreatedByMembershipID: actor, Items: lines})
		want := tc.want
		want.RecordID = map[completeness.Kind]string{completeness.KindCustomer: lead, completeness.KindCompany: tid.String()}[want.Kind]
		requireMissing(t, want, err)
		require.Empty(t, quotes.Store, name)

		// a quotation made while both were known cannot be revised once either is gone
		qid, err := command.NewCreateQuotationHandler(fakeUoW{}, quotes, documentnumbertest.NewFakeAllocator(), catalog, quotationtest.Policy{}, quotationtest.SupplyStates{}, std30(), now, qID).
			Handle(t.Context(), command.CreateQuotationCommand{TenantID: tid, CustomerLeadID: lead, CreatedByMembershipID: actor, Items: lines})
		require.NoError(t, err, name)
		err = command.NewReviseQuotationHandler(fakeUoW{}, quotes, approvaltest.NewFakeRepository(), catalog, quotationtest.Policy{}, tc.states, std30(), now).
			Handle(t.Context(), command.ReviseQuotationCommand{TenantID: tid, QuotationID: qid, CustomerLeadID: lead, RevisedByMembership: actor, Items: lines})
		requireMissing(t, want, err)
		q, err := quotes.GetByID(t.Context(), tid, qid)
		require.NoError(t, err, name)
		require.Len(t, q.Revisions(), 1, name)
	}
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
	tid, actor := tenant.ID(uuid.NewString()), membership.ID(uuid.NewString())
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

// GSTR-1 needs an HSN on every taxable sale: a product without one is refused when it is priced, naming
// the line, and nothing is stored.
func TestSalesGST_AProductWithoutAnHSNIsNotQuoted(t *testing.T) {
	t.Parallel()
	good, bare := uuid.NewString(), uuid.NewString()
	catalog := quotationtest.NewFakeCatalog()
	catalog.Prices[good] = quotationtest.DefaultPrice(good)
	noHSN := quotationtest.DefaultPrice(bare)
	noHSN.HSN = ""
	catalog.Prices[bare] = noHSN
	quotes := quotationtest.NewFakeRepository()
	create := command.NewCreateQuotationHandler(fakeUoW{}, quotes, documentnumbertest.NewFakeAllocator(),
		catalog, quotationtest.Policy{}, quotationtest.SupplyStates{}, std30(), now, qID)
	tid := tenant.ID(uuid.NewString())
	_, err := create.Handle(t.Context(), command.CreateQuotationCommand{
		TenantID: tid, CustomerLeadID: uuid.NewString(), CreatedByMembershipID: membership.ID(uuid.NewString()),
		Items: []command.QuotationLine{{ProductID: good, Quantity: 1}, {ProductID: bare, Quantity: 1}},
	})
	requireMissing(t, completeness.MissingError{Kind: "product", RecordID: bare, RecordName: "Item", Field: "hsn_code", Action: "quoting", Path: "items[1].product_id"}, err)
	require.Empty(t, quotes.Store, "a refused quotation stores nothing")
}

// GST 2.0: a product at the 40% slab quotes; one above the highest slab, or at a retired slab, is
// refused when it is priced.
func TestSalesGST_TheFortyPercentSlabQuotesAndAboveItIsRefused(t *testing.T) {
	t.Parallel()
	for rate, ok := range map[int32]bool{4000: true, 4001: false, 1200: false, 2800: false} {
		product := uuid.NewString()
		catalog := quotationtest.NewFakeCatalog()
		price := quotationtest.DefaultPrice(product)
		price.GstRateBps = rate
		catalog.Prices[product] = price
		create := command.NewCreateQuotationHandler(fakeUoW{}, quotationtest.NewFakeRepository(), documentnumbertest.NewFakeAllocator(),
			catalog, quotationtest.Policy{}, quotationtest.SupplyStates{}, std30(), now, qID)
		_, err := create.Handle(t.Context(), command.CreateQuotationCommand{
			TenantID: tenant.ID(uuid.NewString()), CustomerLeadID: uuid.NewString(), CreatedByMembershipID: membership.ID(uuid.NewString()),
			Items: []command.QuotationLine{{ProductID: product, Quantity: 1}},
		})
		if ok {
			require.NoError(t, err, "rate %d", rate)
		} else {
			require.ErrorIs(t, err, quotation.ErrInvalid, "rate %d", rate)
		}
	}
}

// requireMissing asserts err is (or wraps) the missing-field problem want.
func requireMissing(t *testing.T, want completeness.MissingError, err error) {
	t.Helper()
	var m *completeness.MissingError
	require.ErrorAs(t, err, &m)
	require.Equal(t, want, *m)
}
