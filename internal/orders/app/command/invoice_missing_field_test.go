package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

// packedOrder is a packed order (the step before its invoice) and its customer lead.
func packedOrder(t *testing.T) (*ordertest.FakeRepository, tenant.ID, order.ID, membership.ID, string) {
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
func issueWith(t *testing.T, parties quotationtest.SupplyStates, stock *fakeStockGuard) (tenant.ID, string, error) {
	t.Helper()
	orders, tid, orderID, actor, lead := packedOrder(t)
	invoices := invoicetest.NewFakeRepository()
	deps := invoiceDeps(stock)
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

// The invoice prints the company's state: no invoice until its address records one.
func TestIssueInvoice_CompanyWithoutState(t *testing.T) {
	t.Parallel()
	tid, _, err := issueWith(t, quotationtest.SupplyStates{NoCompanyState: true, NoCustomerState: true}, stockFresh())
	requireMissing(t, completeness.MissingError{Kind: completeness.KindCompany, RecordID: tid.String(), RecordName: quotationtest.CompanyName,
		Field: "state", Action: completeness.ActionInvoicing}, err)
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

// Complete parties and stock issue the invoice.
func TestIssueInvoice_CompleteRecordsIssue(t *testing.T) {
	t.Parallel()
	_, _, err := issueWith(t, quotationtest.SupplyStates{}, stockFresh())
	require.NoError(t, err)
}

// Owner 2026-12-14: an imported batch without a batch number is never invoiced (the number is printed on
// every pharma invoice); Inventory names the field the held batch misses, and the invoice refuses with it.
func TestIssueInvoice_HeldBatchWithoutNumber(t *testing.T) {
	t.Parallel()
	stock := &fakeStockGuard{noMRP: &command.HeldBatch{ID: "b2", Number: "ITEM-1||2027-03|50.00", Field: "batch_number"}}
	_, _, err := issueWith(t, quotationtest.SupplyStates{}, stock)
	requireMissing(t, completeness.MissingError{Kind: completeness.KindBatch, RecordID: "b2", RecordName: "ITEM-1||2027-03|50.00",
		Field: "batch_number", Action: completeness.ActionInvoicing}, err)
}
