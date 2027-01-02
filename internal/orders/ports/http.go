package ports

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/completenesshttp"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// AddRoutes registers Orders HTTP handlers on mux per Mat Ryer 2024 canon.
//
// NOTE on the /orders/orders/{orderId} shape: the module hosts TWO
// collections (quotations + orders) under one prefix, so a flat
// /api/v1/orders/{orderId} wildcard is ambiguous against
// /api/v1/orders/quotations/{quotationId} in Go 1.22 ServeMux (e.g.
// GET {orderId}/invoice vs quotations/{quotationId} both match
// /orders/quotations/invoice — neither more specific; registration panics,
// proven by TestArch_RouteRegistration_NoConflicts). The explicit collection
// segment is therefore deliberate, not an oversight.
//
// Routes (all under /api/v1/orders/):
//
//	POST quotations                          create draft (quotations.manage)
//	GET  quotations                          list         (quotations.read)
//	GET  quotations/pricing-rules            the caller's own pricing rules (quotations.manage)
//	GET  quotations/{quotationId}            read         (quotations.read)
//	POST quotations/{quotationId}/revise     revise       (quotations.manage)
//	POST quotations/{quotationId}/approve    approve+seed order (quotations.manage)
//	POST quotations/{quotationId}/reject     reject       (quotations.manage)
//	GET  orders                              list         (orders.read)
//	POST orders/export                       the order list as a file (orders.read + orders.export)
//	POST receivables/export                  the Due list as a file (payments.read + payments.export)
//	POST customer-accounts/export            the customers list as a file (payments.read + payments.export)
//	GET  orders/{orderId}                    read         (orders.read)
//	POST orders/{orderId}/confirm            confirm      (orders.manage)
//	POST orders/{orderId}/pack               pack         (orders.manage)
//	POST orders/{orderId}/invoice            invoice      (orders.manage)
//	POST orders/{orderId}/cancel             cancel       (orders.manage)
//	POST orders/{orderId}/complete           complete     (orders.manage)
//	GET  orders/{orderId}/invoice            read invoice (invoices.read)
//	GET  invoices                             invoices list (invoices.read)
//	GET  invoices/{invoiceId}                 read one invoice (invoices.read)
//	GET  orders/{orderId}/payments           list payments (orders.read)
//	POST orders/{orderId}/payments           record payment (payments.record)
//	POST orders/{orderId}/payments/{paymentId}/reversals  take a refund back (payments.record)
//	POST credit-notes/{creditNoteId}/restocks/retry  asks Inventory again to receive a note's goods (orders.manage)
//	POST credit-notes/{creditNoteId}/reversals    debit note undoing a wrong credit note (write_offs.approve)
//	POST orders/{orderId}/credit-notes       operator credit note / return (orders.manage)
//	POST quotations/{quotationId}/discount-approvals ask for the tip's discount (quotations.manage)
//	POST orders/{orderId}/write-offs         write off, or ask for it  (write_offs.manage)
//	GET  orders/{orderId}/write-offs         an order's write-offs     (invoices.read)
//	POST orders/{orderId}/write-offs/{writeOffId}/reversals  take one back (write_offs.approve)
//	GET  approvals?box=to_decide|mine&kind=  a box of requests         (any approvals or Orders read permission; the rule filters)
//	GET  approvals/{approvalId}              one request               (any approvals or Orders read permission; the rule decides)
//	POST approvals/{approvalId}/approve|reject                         (any approvals permission; the rule decides)
//	POST approvals/bulk-approve              approve up to 50 at once   (any approvals permission; the rule decides each)
//	POST approvals/{approvalId}/cancel       withdraw your own         (any approvals or Orders read permission; the requester only)
//	GET  receivables                        what customers owe (payments.read)
//	GET  receivables/{invoiceId}             one receivable + reminder log (payments.read)
//	GET  opening-receivables/{openingReceivableId}           one opening receivable (payments.read)
//	POST opening-receivables/{openingReceivableId}/credit-notes  a return against an opening bill (write_offs.approve)
//	PATCH opening-receivables/{openingReceivableId}          fill a bill's missing number once (customers.import)
//	POST opening-receivables/{openingReceivableId}/cancellations  cancel a wrong entry (customers.import)
//	POST invoices/{invoiceId}/due-date-changes  move a due date (credit.manage)
//	POST invoices/{invoiceId}/reminders      log a reminder (payments.record)
//	GET customer-accounts                    the customers who owe or have an account, longest overdue first (payments.read)
//	GET/PUT customer-accounts/{leadId}       a customer's credit terms, limit and hold (payments.read / credit.manage)
//	POST customer-accounts/bulk              a chunk of the workbook importer's customers (customers.import)
//	POST customer-accounts/bulk/retry        land an Import inbox row of that kind again (customers.import)
//	POST opening-receivables/bulk            a chunk of the workbook importer's customer open bills (customers.import)
//	POST opening-receivables/bulk/retry      land an Import inbox row of that kind again (customers.import)
//	GET  cheques, cheques/{chequeId}         the cheque register (payments.read)
//	POST cheques, PUT cheques/{id}/allocations   log a cheque, set what it pays (payments.record)
//	POST receipts, GET receipts, GET receipts/{receiptId}   money received, with or without bills (payments.record / read)
//	POST receipts/{receiptId}/cancellations|refunds          cancel a receipt, refund its money on account (payments.record)
//	POST advance-refunds/{advanceRefundId}/reversals         undo an advance refund (payments.record)
//	POST credit-applications, credit-applications/{applicationId}/reversals   apply credit, undo it (payments.record)
//	GET  credit-applications?party_id=|source_id=|target_id=   a customer's, source's or target's applications (payments.read)
//	GET  imports/{importId}/credit-application-proposals   an import's credits applied oldest first, previewed (payments.read)
//	POST imports/{importId}/credit-applications   apply it for every customer that has not moved (payments.record)
//	GET  customers/{customerLeadId}/credits                    a customer's credits still to apply (payments.read)
//	GET  customers/{customerLeadId}/statements                  a customer's statement of account (payments.read)
//	POST, GET schemes; GET, PATCH schemes/{id}; POST schemes/{id}/{activations,deactivations}; GET applicable-schemes
//	                                         free schemes (quotations.read; writes schemes.manage)
//	POST, GET price-lists; GET, PATCH price-lists/{id}; PUT price-lists/{id}/items;
//	POST price-lists/{id}/{activations,withdrawals}
//	                                         PTR, PTS and party price lists (price_lists.read/.write)
//	GET  applicable-rates                    the list rates a customer's quotation takes today (quotations.read)
//	POST cheques/{id}/{deposits,clearances,bounces,representations,returns,notices,settlements}
//	                                         move a cheque through the bank (cheques.reconcile)
func AddRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	if verifier == nil || stampValidator == nil {
		return
	}
	p := permission.IdentityPermissions.Orders
	quoteRead := authn.RequirePermission(verifier, stampValidator, p.Quotations.Read)
	quoteManage := authn.RequirePermission(verifier, stampValidator, p.Quotations.Manage)
	orderRead := authn.RequirePermission(verifier, stampValidator, p.Orders.Read)
	orderManage := authn.RequirePermission(verifier, stampValidator, p.Orders.Manage)
	// the warehouse packs without the right to edit or approve orders
	orderPack := authn.RequireAnyPermission(verifier, stampValidator, p.Orders.Manage, p.Orders.Pack)
	invoiceRead := authn.RequirePermission(verifier, stampValidator, p.Invoices.Read)
	paymentRecord := authn.RequirePermission(verifier, stampValidator, p.Payments.Record)

	// Price lists (price_lists_http.go).
	priceListRead := authn.RequirePermission(verifier, stampValidator, p.PriceLists.Read)
	priceListWrite := authn.RequirePermission(verifier, stampValidator, p.PriceLists.Write)
	mux.Handle("POST /api/v1/orders/price-lists", priceListWrite(handleCreatePriceList(log, a)))
	mux.Handle("GET /api/v1/orders/price-lists", priceListRead(handleListPriceLists(log, a)))
	mux.Handle("GET /api/v1/orders/price-lists/{priceListId}", priceListRead(handleGetPriceList(log, a)))
	mux.Handle("PATCH /api/v1/orders/price-lists/{priceListId}", priceListWrite(handleUpdatePriceList(log, a)))
	mux.Handle("PUT /api/v1/orders/price-lists/{priceListId}/items", priceListWrite(handleSetPriceListItems(log, a)))
	mux.Handle("POST /api/v1/orders/price-lists/{priceListId}/activations", priceListWrite(handleSetPriceListActive(log, a, true)))
	mux.Handle("POST /api/v1/orders/price-lists/{priceListId}/withdrawals", priceListWrite(handleSetPriceListActive(log, a, false)))

	// Free schemes (schemes_http.go).
	schemeManage := authn.RequirePermission(verifier, stampValidator, p.Schemes.Manage)
	mux.Handle("POST /api/v1/orders/schemes", schemeManage(handleCreateScheme(log, a)))
	mux.Handle("GET /api/v1/orders/schemes", quoteRead(handleListSchemes(log, a)))
	mux.Handle("GET /api/v1/orders/applicable-schemes", quoteRead(handleApplicableSchemes(log, a)))
	mux.Handle("GET /api/v1/orders/applicable-rates", quoteRead(handleApplicableRates(log, a)))
	mux.Handle("GET /api/v1/orders/schemes/{schemeId}", quoteRead(handleGetScheme(log, a)))
	mux.Handle("PATCH /api/v1/orders/schemes/{schemeId}", schemeManage(handleUpdateScheme(log, a)))
	mux.Handle("POST /api/v1/orders/schemes/{schemeId}/activations", schemeManage(handleSetSchemeActive(log, a, true)))
	mux.Handle("POST /api/v1/orders/schemes/{schemeId}/deactivations", schemeManage(handleSetSchemeActive(log, a, false)))

	mux.Handle("POST /api/v1/orders/quotations", quoteManage(handleCreateQuotation(log, a)))
	mux.Handle("GET /api/v1/orders/quotations", quoteRead(handleListQuotations(log, a)))
	mux.Handle("GET /api/v1/orders/quotations/pricing-rules", quoteManage(handleQuotationPricingRules(log, a)))
	mux.Handle("GET /api/v1/orders/quotations/{quotationId}", quoteRead(handleGetQuotation(log, a)))
	mux.Handle("POST /api/v1/orders/quotations/{quotationId}/revise", quoteManage(handleReviseQuotation(log, a)))
	mux.Handle("POST /api/v1/orders/quotations/{quotationId}/approve", quoteManage(handleApproveQuotation(log, a)))
	mux.Handle("POST /api/v1/orders/quotations/{quotationId}/reject", quoteManage(handleRejectQuotation(log, a)))

	mux.Handle("GET /api/v1/orders/orders", orderRead(handleListOrders(log, a)))
	mux.Handle("GET /api/v1/orders/orders/{orderId}", orderRead(handleGetOrder(log, a)))
	mux.Handle("POST /api/v1/orders/orders/{orderId}/confirm", orderManage(handleConfirmOrder(log, a)))
	mux.Handle("POST /api/v1/orders/orders/{orderId}/pack", orderPack(handlePackOrder(log, a)))
	mux.Handle("POST /api/v1/orders/orders/{orderId}/invoice", orderManage(handleInvoiceOrder(log, a)))
	mux.Handle("POST /api/v1/orders/orders/{orderId}/cancel", orderManage(handleCancelOrder(log, a)))
	mux.Handle("POST /api/v1/orders/orders/{orderId}/cancellations/retry", orderManage(handleRetryOrderCancellation(log, a)))
	mux.Handle("POST /api/v1/orders/orders/{orderId}/stock-releases/retry", orderManage(handleRetryStockRelease(log, a)))
	mux.Handle("POST /api/v1/orders/credit-notes/{creditNoteId}/restocks/retry", orderManage(handleRetryRestock(log, a)))
	mux.Handle("POST /api/v1/orders/orders/{orderId}/stock-reservations", orderManage(handleRetryReservation(log, a)))
	mux.Handle("POST /api/v1/orders/orders/{orderId}/shortage-choices", orderManage(handleShortageChoice(log, a)))
	mux.Handle("POST /api/v1/orders/orders/{orderId}/amendments", orderManage(handleAmendOrder(log, a)))
	mux.Handle("POST /api/v1/orders/orders/{orderId}/complete", orderManage(handleCompleteOrder(log, a)))
	mux.Handle("GET /api/v1/orders/orders/{orderId}/invoice", invoiceRead(handleGetInvoice(log, a)))
	mux.Handle("GET /api/v1/orders/orders/{orderId}/payments", orderRead(handleListPayments(log, a)))
	mux.Handle("POST /api/v1/orders/orders/{orderId}/payments", paymentRecord(handleRecordPayment(log, a)))
	mux.Handle("POST /api/v1/orders/orders/{orderId}/payments/{paymentId}/reversals", paymentRecord(handleReverseRefund(log, a)))
	mux.Handle("POST /api/v1/orders/orders/{orderId}/credit-notes", orderManage(handleMintCreditNote(log, a)))
	mux.Handle("GET /api/v1/orders/orders/{orderId}/credit-notes", invoiceRead(handleListCreditNotes(log, a)))

	addExportRoutes(mux, log, a, verifier, stampValidator, exporter, requests)
	addReportRoutes(mux, log, a, verifier, stampValidator, exporter, requests)

	// the sales targets live beside the orders (api/v1/sales-targets)
	AddTargetRoutes(mux, log, a, verifier, stampValidator)

	// Discount and write-off approvals (approvals_http.go).
	// The approval reads and decisions are open to a member who may ask for an approval or decide
	// one (any of the four permissions). Inside that gate the decide rule in the command and the
	// reads is the finer authorisation (the kind's approving permission, the reporting chain, the
	// rank and the limit), and they are the caller's own company's only.
	writeOffsManage := authn.RequirePermission(verifier, stampValidator, p.WriteOffs.Manage)
	approvals := authn.RequireAnyPermission(verifier, stampValidator,
		p.Quotations.Manage, p.WriteOffs.Manage, p.Discounts.Approve, p.WriteOffs.Approve)
	// A requester's own reads and their withdraw are reachable with any Orders permission as well
	// (APR-M13): a member who asked and has since lost both asking permissions (a move to a
	// read-only role) can still see and take back their own pending request. The rule still
	// decides: only the requester withdraws, and a member below the decide rule sees only their own.
	ownApprovals := authn.RequireAnyPermission(verifier, stampValidator,
		p.Quotations.Manage, p.WriteOffs.Manage, p.Discounts.Approve, p.WriteOffs.Approve,
		p.Quotations.Read, p.Orders.Read, p.Invoices.Read)
	mux.Handle("POST /api/v1/orders/quotations/{quotationId}/discount-approvals", quoteManage(handleRequestDiscountApproval(log, a)))
	mux.Handle("POST /api/v1/orders/orders/{orderId}/write-offs", writeOffsManage(handlePostWriteOff(log, a)))
	mux.Handle("GET /api/v1/orders/orders/{orderId}/write-offs", invoiceRead(handleListWriteOffs(log, a)))
	mux.Handle("POST /api/v1/orders/orders/{orderId}/write-offs/{writeOffId}/reversals",
		authn.RequirePermission(verifier, stampValidator, p.WriteOffs.Approve)(handleReverseWriteOff(log, a)))
	mux.Handle("GET /api/v1/orders/approvals", authn.RejectTenantScope(ownApprovals(handleListApprovals(log, a))))
	mux.Handle("GET /api/v1/orders/approvals/{approvalId}", authn.RejectTenantScope(ownApprovals(handleGetApproval(log, a))))
	mux.Handle("POST /api/v1/orders/approvals/bulk-approve", authn.RejectTenantScope(approvals(handleBulkApprove(log, a))))
	mux.Handle("POST /api/v1/orders/approvals/{approvalId}/approve", authn.RejectTenantScope(approvals(handleDecideApproval(log, a, command.ActionApprove))))
	mux.Handle("POST /api/v1/orders/approvals/{approvalId}/reject", authn.RejectTenantScope(approvals(handleDecideApproval(log, a, command.ActionReject))))
	mux.Handle("POST /api/v1/orders/approvals/{approvalId}/cancel", authn.RejectTenantScope(ownApprovals(handleDecideApproval(log, a, command.ActionWithdraw))))

	// receivables (invoice due dates): what customers owe, a due-date extension, the reminder log
	creditManage := authn.RequirePermission(verifier, stampValidator, p.Credit.Manage)
	paymentRead := authn.RequirePermission(verifier, stampValidator, p.Payments.Read)
	mux.Handle("GET /api/v1/orders/invoices", invoiceRead(handleListInvoices(log, a)))
	mux.Handle("GET /api/v1/orders/invoices/{invoiceId}", invoiceRead(handleGetInvoiceByID(log, a)))
	mux.Handle("GET /api/v1/orders/credit-notes/{creditNoteId}", invoiceRead(handleGetCreditNoteByID(log, a)))
	mux.Handle("POST /api/v1/orders/credit-notes/{creditNoteId}/reversals",
		authn.RequirePermission(verifier, stampValidator, p.WriteOffs.Approve)(handleReverseCreditNote(log, a)))
	mux.Handle("POST /api/v1/orders/credit-notes/{creditNoteId}/reversals/retry",
		authn.RequirePermission(verifier, stampValidator, p.WriteOffs.Approve)(handleRetryCreditNoteReversal(log, a)))
	mux.Handle("POST /api/v1/orders/credit-notes/{creditNoteId}/reversals/abandonments",
		authn.RequirePermission(verifier, stampValidator, p.WriteOffs.Approve)(handleAbandonCreditNoteReversal(log, a)))
	mux.Handle("GET /api/v1/orders/receivables", paymentRead(handleListReceivables(log, a)))
	mux.Handle("GET /api/v1/orders/receivables/{invoiceId}", paymentRead(handleGetReceivable(log, a)))
	// opening receivables (workbook importer): what a customer owed at the cut-over
	// its value and rate are typed from the old books, so it takes the authority that approves forgiving money
	writeOffsApprove := authn.RequirePermission(verifier, stampValidator, p.WriteOffs.Approve)
	mux.Handle("GET /api/v1/orders/opening-receivables/{openingReceivableId}", paymentRead(handleGetOpeningReceivable(log, a)))
	// a bill imported without its number is completed once, by who may import the customers' open bills
	customersImport := authn.RequirePermission(verifier, stampValidator, p.Customers.Import)
	mux.Handle("PATCH /api/v1/orders/opening-receivables/{openingReceivableId}", customersImport(handleFillOpeningReceivable(log, a)))
	mux.Handle("POST /api/v1/orders/opening-receivables/{openingReceivableId}/cancellations", customersImport(handleCancelOpeningReceivable(log, a)))
	mux.Handle("POST /api/v1/orders/opening-receivables/{openingReceivableId}/credit-notes", writeOffsApprove(handleMintOpeningCreditNote(log, a)))
	mux.Handle("POST /api/v1/orders/invoices/{invoiceId}/due-date-changes", creditManage(handleChangeDueDate(log, a)))
	mux.Handle("POST /api/v1/orders/invoices/{invoiceId}/reminders", paymentRecord(handleLogReminder(log, a)))
	// customer accounts: credit terms, limit and hold of one customer; the credit gate reads them at confirm
	mux.Handle("GET /api/v1/orders/customer-accounts", paymentRead(handleListCustomerAccounts(log, a)))
	mux.Handle("GET /api/v1/orders/customer-accounts/{leadId}", paymentRead(handleGetCustomerAccount(log, a)))
	mux.Handle("PUT /api/v1/orders/customer-accounts/{leadId}", creditManage(handleSetCustomerAccount(log, a)))

	// apply credit plan 2 T13: receipts (money received, with or without bills, a token for an order), the applications
	// of a customer's credit to its bills and their reversals, the refunds of a receipt's money on account and their
	// reversals (receipts_http.go, credit_applications_http.go). Writes are orders.payments.record, reads
	// orders.payments.read; every one is narrowed by the caller's lead scope.
	mux.Handle("POST /api/v1/orders/receipts", paymentRecord(handleRecordReceipt(log, a)))
	mux.Handle("GET /api/v1/orders/receipts", paymentRead(handleListReceipts(log, a)))
	mux.Handle("GET /api/v1/orders/receipts/{receiptId}", paymentRead(handleGetReceipt(log, a)))
	mux.Handle("POST /api/v1/orders/receipts/{receiptId}/cancellations", paymentRecord(handleCancelReceipt(log, a)))
	mux.Handle("POST /api/v1/orders/receipts/{receiptId}/retry", paymentRecord(handleRetryTokenReceipt(log, a)))
	mux.Handle("POST /api/v1/orders/receipts/{receiptId}/cancellations/retry", paymentRecord(handleRetryReceiptCancel(log, a)))
	mux.Handle("POST /api/v1/orders/receipts/{receiptId}/effect-dismissals", paymentRecord(handleDismissReceiptEffect(log, a)))
	mux.Handle("POST /api/v1/orders/receipts/{receiptId}/refunds", paymentRecord(handleRefundAdvance(log, a)))
	mux.Handle("POST /api/v1/orders/advance-refunds/{advanceRefundId}/reversals", paymentRecord(handleReverseAdvanceRefund(log, a)))
	mux.Handle("POST /api/v1/orders/credit-applications", paymentRecord(handleApplyCredit(log, a)))
	mux.Handle("POST /api/v1/orders/credit-applications/{applicationId}/reversals", paymentRecord(handleReverseCreditApplication(log, a)))
	// apply credit plan 2 T14: the applications of a customer's, a source's or a target's credit, and a customer's credits
	// still to apply (the apply dialog's sources), each probed for the caller's lead scope
	mux.Handle("GET /api/v1/orders/credit-applications", paymentRead(handleListCreditApplications(log, a)))
	mux.Handle("GET /api/v1/orders/customers/{customerLeadId}/credits", paymentRead(handleGetCustomerCredits(log, a)))
	mux.Handle("GET /api/v1/orders/customers/{customerLeadId}/statements", paymentRead(handleGetCustomerStatement(log, a)))
	// apply credit 3: an import's credits applied oldest first for every customer (import_credits_http.go)
	mux.Handle("GET /api/v1/orders/imports/{importId}/credit-application-proposals", paymentRead(handleImportCreditPreview(log, a)))
	mux.Handle("POST /api/v1/orders/imports/{importId}/credit-applications", paymentRecord(handleApplyImportCredits(log, a)))

	// the cheque register: logging is payments.record (a rep logs a cheque in the field), every
	// step that moves it through the bank is orders.cheques.reconcile (accounts)
	reconcile := authn.RequirePermission(verifier, stampValidator, p.Cheques.Reconcile)
	mux.Handle("GET /api/v1/orders/cheques", paymentRead(handleListCheques(log, a)))
	mux.Handle("GET /api/v1/orders/cheques/{chequeId}", paymentRead(handleGetCheque(log, a)))
	mux.Handle("POST /api/v1/orders/cheques", paymentRecord(handleRecordCheque(log, a)))
	mux.Handle("POST /api/v1/orders/cheque-series", paymentRecord(handleRecordChequeSeries(log, a)))
	mux.Handle("PUT /api/v1/orders/cheques/{chequeId}/allocations", paymentRecord(handleSetChequeAllocations(log, a)))
	mux.Handle("POST /api/v1/orders/cheques/{chequeId}/deposits", reconcile(handleDepositCheque(log, a)))
	mux.Handle("POST /api/v1/orders/cheques/{chequeId}/clearances", reconcile(handleClearCheque(log, a)))
	mux.Handle("POST /api/v1/orders/cheques/{chequeId}/bounces", reconcile(handleBounceCheque(log, a)))
	mux.Handle("POST /api/v1/orders/cheques/{chequeId}/representations", reconcile(handleRepresentCheque(log, a)))
	mux.Handle("POST /api/v1/orders/cheques/{chequeId}/returns", reconcile(handleReturnCheque(log, a)))
	mux.Handle("POST /api/v1/orders/cheques/{chequeId}/notices", reconcile(handleChequeNotice(log, a)))
	mux.Handle("POST /api/v1/orders/cheques/{chequeId}/complaints", reconcile(handleFileChequeComplaint(log, a)))
	mux.Handle("POST /api/v1/orders/cheques/{chequeId}/settlements", reconcile(handleSettleCheque(log, a)))
	mux.Handle("POST /api/v1/orders/cheques/{chequeId}/deposit-reversals", reconcile(handleUndoChequeStep(log, a, "undo cheque deposit", a.Commands.UndoChequeDeposit)))
	mux.Handle("POST /api/v1/orders/cheques/{chequeId}/clearance-reversals", reconcile(handleUndoChequeStep(log, a, "undo cheque clearance", a.Commands.UndoChequeClearance)))
	mux.Handle("POST /api/v1/orders/cheques/{chequeId}/settlement-reversals", reconcile(handleUndoChequeStep(log, a, "undo cheque settlement", a.Commands.UndoChequeSettlement)))

	// deposit slips: accounts' own documents (they list cheques of every customer), so every route is
	// orders.cheques.reconcile and none is narrowed by a lead scope
	mux.Handle("GET /api/v1/orders/deposit-slips", reconcile(handleListDepositSlips(log, a)))
	mux.Handle("POST /api/v1/orders/deposit-slips", reconcile(handleCreateDepositSlip(log, a)))
	mux.Handle("GET /api/v1/orders/deposit-slips/{slipId}", reconcile(handleGetDepositSlip(log, a)))
	mux.Handle("PUT /api/v1/orders/deposit-slips/{slipId}/cheques", reconcile(handleSetDepositSlipCheques(log, a)))
	mux.Handle("POST /api/v1/orders/deposit-slips/{slipId}/deposits", reconcile(handleDepositSlip(log, a)))
	mux.Handle("POST /api/v1/orders/deposit-slips/{slipId}/clearances", reconcile(handleClearDepositSlip(log, a)))
}

// handleListCreditNotes is GET /orders/orders/{orderId}/credit-notes (LB-9): the credit notes of the
// order's invoice, oldest first, under the order's lead scope (404 order_not_found outside it).
func handleListCreditNotes(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		id, ok := parseOrderID(w, r)
		if !ok {
			return
		}
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "list credit notes: scope", err)
			return
		}
		size, ok := httpanswer.PageSize(w, r.URL.Query().Get("page_size"))
		if !ok {
			return
		}
		vs, err := a.Queries.ListCreditNotesByOrder.Handle(r.Context(), query.ListCreditNotesByOrderQuery{TenantID: tenancy.ID(effTenant), OrderID: id, Scope: scope})
		if errors.Is(err, query.ErrOrderNotFound) {
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOrderNotFound, "")
			return
		}
		if err != nil {
			internal(w, log, r, "list credit notes", err)
			return
		}
		page := pagination.FirstPage(vs, size)
		out := ListCreditNotesResponse{CreditNotes: make([]CreditNoteDto, 0, len(page.Items)), HasMore: page.HasMore}
		for _, v := range page.Items {
			out.CreditNotes = append(out.CreditNotes, creditNoteToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// handleMintCreditNote is the operator-driven post-delivery return (BRD §A-014):
// mint a credit_note (partial amount allowed) against the order's invoice. The
// pre-delivery cancellation_note is saga-only (the order-cancel compensation
// subscriber), never issued here.
func handleMintCreditNote(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, orderID, ok := actorTenantOrder(w, r)
		if !ok {
			return
		}
		_, operator, ok := creditAuthor(w, r)
		if !ok {
			return
		}
		var req MintCreditNoteRequest
		if !decode(w, r, &req) {
			return
		}
		// ADR 0076 W1: the order must be in the caller's scope (404 order_not_found), else the command never runs.
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "mint credit note: scope", err)
			return
		}
		inv, err := a.Queries.GetInvoiceByOrder.Handle(r.Context(), query.GetInvoiceByOrderQuery{TenantID: tid, OrderID: orderID, Scope: scope})
		switch {
		case errors.Is(err, query.ErrOrderNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOrderNotFound, "")
			return
		case errors.Is(err, query.ErrInvoiceNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeInvoiceNotFound, "order has no invoice to credit")
			return
		case err != nil:
			internal(w, log, r, "mint credit note: load invoice", err)
			return
		}
		lines, ok := creditLineRequests(w, req.Lines)
		if !ok {
			return
		}
		res, err := a.Commands.MintCreditNote.Handle(r.Context(), command.MintCreditNoteCommand{
			TenantID:                 tid,
			InvoiceID:                invoice.ID(inv.ID),
			Kind:                     invoicenumber.KindCreditNote.String(),
			Reason:                   req.Reason,
			Lines:                    lines,
			IssuedByMembership:       actor,
			IssuedByOperatorPersonID: operator,
		})
		switch {
		case writeNoteLineRefusal(w, err):
		case errors.Is(err, command.ErrGoodsNotDispatched):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeGoodsNotDispatched, err.Error())
		case writeSeriesFull(w, err):
			// the credit-note series has no number left this financial year within 16 characters
		case errors.Is(err, creditnote.ErrExceedsInvoice):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeCreditNoteExceedsInvoice, err.Error())
		case errors.Is(err, creditnote.ErrTooManyCreditNotes):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeCreditNoteLimitReached, err.Error())
		case errors.Is(err, invoice.ErrNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeInvoiceNotFound, "order has no invoice to credit")
		case errors.Is(err, textlimit.ErrInvalid):
			te, _ := textlimit.Of(err)
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
		case errors.Is(err, creditnote.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeCreditNoteInvalid, err.Error())
		case err != nil:
			internal(w, log, r, "mint credit note", err)
		default:
			answerOrderChildWrite(w, log, r, a, tid, orderID, "mint credit note", http.StatusCreated, MintCreditNoteResponse{
				CreditNoteID:  res.CreditNoteID.String(),
				NumberDisplay: res.NumberDisplay,
			})
		}
	})
}

// creditLineRequests maps a credit note's lines to the domain's, refusing a batch_id that is no id.
func creditLineRequests(w http.ResponseWriter, in []MintCreditNoteLineRequest) ([]creditnote.LineRequest, bool) {
	lines := make([]creditnote.LineRequest, len(in))
	for i, l := range in {
		returns := make([]creditnote.Return, len(l.Returns))
		for j, ret := range l.Returns {
			batchID, ok := canonicalBodyID(w, "batch_id", ret.BatchID)
			if !ok {
				return nil, false
			}
			returns[j] = creditnote.Return{BatchID: batchID, Qty: ret.Qty, Condition: creditnote.Condition(ret.Condition), Free: ret.Free}
		}
		lines[i] = creditnote.LineRequest{Line: l.Line, TaxablePaise: l.TaxableValuePaise, Returns: returns}
	}
	return lines, true
}

// writeNoteLineRefusal answers a refused line of a credit note, naming its field so the form points at it, and
// reports whether err was one.
func writeNoteLineRefusal(w http.ResponseWriter, err error) bool {
	le, ok := creditnote.IsLineError(err)
	if !ok {
		return false
	}
	code := errCodeCreditNoteInvalid
	switch {
	case errors.Is(le, creditnote.ErrExceedsInvoice):
		code = errCodeCreditNoteExceedsInvoice
	case errors.Is(le, creditnote.ErrReturnExceedsShipped):
		code = errCodeReturnExceedsShipped
	case errors.Is(le, creditnote.ErrBatchNotOnLine):
		code = errCodeBatchNotOnLine
	}
	field := cmp.Or(le.Field, "taxable_value_paise")
	httpanswer.WriteFieldProblem(w, http.StatusUnprocessableEntity, code, err.Error(),
		map[string][]string{fmt.Sprintf("lines[%d].%s", le.Index, field): {code}})
	return true
}

// ----- Quotation handlers ---------------------------------------------------

func handleCreateQuotation(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		var req CreateQuotationRequest
		if !decodeQuotationBody(w, r, &req) {
			return
		}
		lead, ok := canonicalBodyID(w, "customer_lead_id", req.CustomerLeadID)
		if !ok {
			return
		}
		items, ok := toCmdItems(w, req.Items)
		if !ok {
			return
		}
		// ADR 0076 W3: a quotation is created only on a lead in the caller's quotation scope;
		// outside it the lead is as one that does not exist
		scope, err := quotationScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "create quotation: scope", err)
			return
		}
		visible := true
		if lead != "" { // an absent lead is the domain's 422 to give
			// 404 lead_not_found for a lead that does not exist, whatever the caller's scope
			// (the whole-company scope included), and for one outside the scope (review G4 M-1)
			var found bool
			found, visible, err = query.LeadAccess(r.Context(), scope, a.Leads, tenancy.ID(tid), lead)
			if err != nil {
				internal(w, log, r, "create quotation: scope check", err)
				return
			}
			visible = visible && found
		}
		if !visible {
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeLeadNotFound, "")
			return
		}
		id, err := a.Commands.CreateQuotation.Handle(r.Context(), command.CreateQuotationCommand{
			TenantID: tid, CustomerLeadID: lead,
			Items: items, Note: req.Note, CreatedByMembershipID: actor, CreditTermsDays: req.CreditTermsDays,
			MayOverrideRate: authn.Satisfies(r.Context(), permission.IdentityPermissions.Orders.Quotations.OverrideRate),
			CanManageCredit: authn.Satisfies(r.Context(), permission.IdentityPermissions.Orders.Credit.Manage),
		})
		switch {
		case err == nil:
			httpanswer.WriteJSON(w, http.StatusCreated, CreateQuotationResponse{QuotationID: id.String()})
		case mapPricing(w, err):
		case errors.Is(err, command.ErrTermsNeedManage):
			httpanswer.WriteProblem(w, http.StatusForbidden, errCodeTermsNeedManage, err.Error())
		case errors.Is(err, textlimit.ErrInvalid):
			te, _ := textlimit.Of(err)
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
		case errors.Is(err, quotation.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation, err.Error())
		default:
			internal(w, log, r, "create quotation", err)
		}
	})
}

func handleGetQuotation(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseQuotationID(w, r)
		if !ok {
			return
		}
		dto, err := readQuotationDto(r.Context(), a, tid, id, CallerOf(r))
		switch {
		case errors.Is(err, query.ErrQuotationNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeQuotationNotFound, "")
		case err != nil:
			internal(w, log, r, "get quotation", err)
		default:
			httpanswer.WriteJSON(w, http.StatusOK, dto)
		}
	})
}

func handleReviseQuotation(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantQuotation(w, r)
		if !ok {
			return
		}
		var req ReviseQuotationRequest
		if !decodeQuotationBody(w, r, &req) {
			return
		}
		items, ok := toCmdItems(w, req.Items)
		if !ok {
			return
		}
		lead, ok := quotationCustomerInScope(w, log, r, a, tid, id, "revise quotation")
		if !ok {
			return
		}
		err := a.Commands.ReviseQuotation.Handle(r.Context(), command.ReviseQuotationCommand{
			TenantID: tid, QuotationID: id, CustomerLeadID: lead, Items: items, Note: req.Note, RevisedByMembership: actor, CreditTermsDays: req.CreditTermsDays,
			MayOverrideRate: authn.Satisfies(r.Context(), permission.IdentityPermissions.Orders.Quotations.OverrideRate),
			CanManageCredit: authn.Satisfies(r.Context(), permission.IdentityPermissions.Orders.Credit.Manage),
		})
		writeQuotationResult(w, log, r, a, tid, id, "revise quotation", err)
	})
}

// handleAmendOrder is POST /orders/orders/{orderId}/amendments: replace the lines of an order not yet packed, priced
// from the catalogue again; 200 the order as its GET. A confirmed order goes back to be confirmed, so stock is held anew.
func handleAmendOrder(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantOrder(w, r)
		if !ok {
			return
		}
		var req AmendOrderRequest
		if !decodeQuotationBody(w, r, &req) {
			return
		}
		items, ok := toCmdItems(w, req.Items)
		if !ok {
			return
		}
		if !requireOrderInScope(w, log, r, a, tid, id, "amend order") {
			return
		}
		err := a.Commands.AmendOrder.Handle(r.Context(), command.AmendOrderCommand{
			TenantID: tid, OrderID: id, Items: items, By: actor, ApproverRank: CallerOf(r).Rank,
			MayOverrideRate: authn.Satisfies(r.Context(), permission.IdentityPermissions.Orders.Quotations.OverrideRate),
		})
		if writeAmendRefusal(w, err) {
			return
		}
		writeOrderResult(w, log, r, a, tid, id, "amend order", err)
	})
}

// writeAmendRefusal answers an amendment its new lines are refused for, and reports whether err was that.
func writeAmendRefusal(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, quotation.ErrDiscountApprovalRequired):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeDiscountApprovalRequired, "the discount is above your limit: have someone whose limit covers it amend the order")
	case mapPricing(w, err):
	case errors.Is(err, quotation.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation, err.Error())
	default:
		return false
	}
	return true
}

func handleApproveQuotation(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantQuotation(w, r)
		if !ok {
			return
		}
		if !requireQuotationInScope(w, log, r, a, tid, id, "approve quotation") {
			return
		}
		res, err := a.Commands.ApproveQuotation.Handle(r.Context(), command.ApproveQuotationCommand{
			TenantID: tid, QuotationID: id, ApprovedByMembership: actor, ApproverRank: CallerOf(r).Rank,
		})
		switch {
		case err == nil:
			httpanswer.WriteJSON(w, http.StatusOK, ApproveQuotationResponse{OrderID: res.OrderID.String()})
		case errors.Is(err, quotation.ErrDiscountApprovalRequired):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeDiscountApprovalRequired, "the discount is above your limit: ask for approval, or have someone whose limit covers it convert the quotation")
		case mapPricing(w, err):
		case errors.Is(err, quotation.ErrNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeQuotationNotFound, "")
		case errors.Is(err, quotation.ErrInvalidTransition):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeInvalidTransition, err.Error())
		case errors.Is(err, quotation.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation, err.Error())
		default:
			internal(w, log, r, "approve quotation", err)
		}
	})
}

func handleRejectQuotation(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantQuotation(w, r)
		if !ok {
			return
		}
		var req RejectQuotationRequest
		if !decode(w, r, &req) {
			return
		}
		if !requireQuotationInScope(w, log, r, a, tid, id, "reject quotation") {
			return
		}
		// every body check after the scope probe: a quotation outside the scope is told apart by nothing
		if strings.TrimSpace(req.Reason) == "" {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeReasonRequired, "reason is required")
			return
		}
		err := a.Commands.RejectQuotation.Handle(r.Context(), command.RejectQuotationCommand{
			TenantID: tid, QuotationID: id, Reason: req.Reason, RejectedByMembership: actor,
		})
		writeQuotationResult(w, log, r, a, tid, id, "reject quotation", err)
	})
}

// ----- Order handlers -------------------------------------------------------

func handleGetOrder(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseOrderID(w, r)
		if !ok {
			return
		}
		dto, err := readOrderDto(r.Context(), a, tid, id)
		switch {
		case errors.Is(err, query.ErrOrderNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOrderNotFound, "")
		case err != nil:
			internal(w, log, r, "get order", err)
		default:
			httpanswer.WriteJSON(w, http.StatusOK, dto)
		}
	})
}

func handleConfirmOrder(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantOrder(w, r)
		if !ok {
			return
		}
		var req ConfirmOrderRequest
		if r.ContentLength != 0 && !decode(w, r, &req) {
			return
		}
		if !requireOrderInScope(w, log, r, a, tid, id, "confirm order") {
			return
		}
		res, err := a.Commands.ConfirmOrder.Handle(r.Context(), command.ConfirmOrderCommand{
			TenantID: tid, OrderID: id, ConfirmedByMembership: actor,
			OverrideReason: strings.TrimSpace(req.CreditOverrideReason), CanOverride: authn.Satisfies(r.Context(), permission.IdentityPermissions.Orders.Credit.Override),
			TermsDays: req.CreditTermsDays, CanManageCredit: authn.Satisfies(r.Context(), permission.IdentityPermissions.Orders.Credit.Manage),
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[OrderDto]{
			Log: log, What: "orders: read order after confirm order", Status: http.StatusOK, Err: err,
			MapErr: func(w http.ResponseWriter, err error) { mapOrderMutation(w, log, r, err, "confirm order") },
			MayRead: func(ctx context.Context) bool {
				return authn.Satisfies(ctx, permission.IdentityPermissions.Orders.Orders.Read)
			},
			Read: func(ctx context.Context) (OrderDto, error) {
				dto, rerr := readOrderDto(ctx, a, tid, id)
				dto.CreditWarnings = res.CreditWarnings
				return dto, rerr
			},
			Hidden:    func(err error) bool { return errors.Is(err, query.ErrOrderNotFound) },
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}

func handlePackOrder(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantOrder(w, r)
		if !ok {
			return
		}
		// the operator's person when staff pack inside the company's operator scope: the auto-invoice's issuer
		_, operator, ok := creditAuthor(w, r)
		if !ok {
			return
		}
		var req PackOrderRequest
		if !decode(w, r, &req) {
			return
		}
		if !requireOrderInScope(w, log, r, a, tid, id, "pack order") {
			return
		}
		err := a.Commands.PackOrder.Handle(r.Context(), command.PackOrderCommand{
			TenantID: tid, OrderID: id, CarrierName: req.CarrierName, BoxCount: req.BoxCount,
			WeightGrams: req.WeightGrams, ExpectedDeliveryAt: req.ExpectedDeliveryAt, PackedByMembership: actor,
			PackedByOperatorPersonID: operator,
		})
		writeOrderResult(w, log, r, a, tid, id, "pack order", err)
	})
}

func handleInvoiceOrder(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantOrder(w, r)
		if !ok {
			return
		}
		issuer, operator, ok := creditAuthor(w, r)
		if !ok {
			return
		}
		if !requireOrderInScope(w, log, r, a, tid, id, "invoice order") {
			return
		}
		res, err := a.Commands.InvoiceOrder.Handle(r.Context(), command.InvoiceOrderCommand{
			TenantID: tid, OrderID: id, IssuedByMembership: actor,
			Author: invoice.Issuer{MembershipID: issuer, OperatorPersonID: operator},
		})
		if err != nil {
			mapInvoiceOrder(w, log, r, err)
			return
		}
		answerOrderChildWrite(w, log, r, a, tid, id, "invoice order", http.StatusOK,
			InvoiceOrderResponse{InvoiceID: res.InvoiceID.String(), NumberDisplay: res.NumberDisplay})
	})
}

// mapInvoiceOrder maps a failed invoice of an order (err is never nil).
func mapInvoiceOrder(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	switch {
	case writeSeriesFull(w, err):
		// the series has no number left this financial year within 16 characters
	case completenesshttp.WriteProblem(w, err):
		// the company, the buyer or a held batch misses a field invoicing needs (422 missing_field)
	case errors.Is(err, order.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOrderNotFound, "")
	case errors.Is(err, invoice.ErrAlreadyExistsForOrder):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeInvoiceConflict, "")
	case errors.Is(err, order.ErrNotPacked):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeOrderNotPacked, "the order is not packed: it was sent back to quotation or cancelled; pack it again to invoice it")
	case errors.Is(err, quotation.ErrTaxBasisChanged):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeTaxBasisChanged, "the company's or the customer's GST state changed since the quotation was approved: put the state back, or cancel the order and quote again")
	case errors.Is(err, order.ErrStockExpired):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeStockExpired, "the order holds stock that is blocked or too close to its expiry to sell; pick another batch, or cancel the order")
	case errors.Is(err, order.ErrInvalidTransition):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeInvalidTransition, err.Error())
	default:
		internal(w, log, r, "invoice order", err)
	}
}

func handleCancelOrder(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantOrder(w, r)
		if !ok {
			return
		}
		var req CancelOrderRequest
		if !decode(w, r, &req) {
			return
		}
		// the operator's person when staff cancel inside the company's operator scope: the settlement's author pair
		_, operator, ok := creditAuthor(w, r)
		if !ok {
			return
		}
		if !requireOrderInScope(w, log, r, a, tid, id, "cancel order") {
			return
		}
		// every body check after the scope probe: an order outside the scope is told apart by nothing
		if strings.TrimSpace(req.Reason) == "" {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeReasonRequired, "reason is required")
			return
		}
		canRefund := authn.Satisfies(r.Context(), permission.IdentityPermissions.Orders.Payments.Record)
		if req.Money == string(order.MoneyRefund) && !canRefund {
			httpanswer.WriteProblem(w, http.StatusForbidden, errCodeNotPermitted, "a refund needs the right to record payments")
			return
		}
		refund, ok := refundInstruction(w, req.Refund)
		if !ok {
			return
		}
		err := a.Commands.CancelOrder.Handle(r.Context(), command.CancelOrderCommand{
			TenantID: tid, OrderID: id, Reason: req.Reason, CancelledByMembership: actor, OperatorPersonID: operator,
			Money: order.MoneyChoice(req.Money), CanRefund: canRefund, Refund: refund,
		})
		writeOrderResult(w, log, r, a, tid, id, "cancel order", err)
	})
}

func handleCompleteOrder(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantOrder(w, r)
		if !ok {
			return
		}
		if !requireOrderInScope(w, log, r, a, tid, id, "complete order") {
			return
		}
		err := a.Commands.CompleteOrder.Handle(r.Context(), command.CompleteOrderCommand{
			TenantID: tid, OrderID: id, TransitionedByMembership: actor,
		})
		writeOrderResult(w, log, r, a, tid, id, "complete order", err)
	})
}

func handleGetInvoice(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseOrderID(w, r)
		if !ok {
			return
		}
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "get invoice: scope", err)
			return
		}
		v, err := a.Queries.GetInvoiceByOrder.Handle(r.Context(), query.GetInvoiceByOrderQuery{TenantID: tid, OrderID: id, Scope: scope})
		switch {
		case errors.Is(err, query.ErrOrderNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOrderNotFound, "")
		case errors.Is(err, query.ErrInvoiceNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeInvoiceNotFound, "")
		case err != nil:
			internal(w, log, r, "get invoice", err)
		default:
			httpanswer.WriteJSON(w, http.StatusOK, invoiceToDto(*v))
		}
	})
}

func handleListPayments(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseOrderID(w, r)
		if !ok {
			return
		}
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "list payments: scope", err)
			return
		}
		size, ok := httpanswer.PageSize(w, r.URL.Query().Get("page_size"))
		if !ok {
			return
		}
		vs, err := a.Queries.ListPaymentsByOrder.Handle(r.Context(), query.ListPaymentsByOrderQuery{TenantID: tid, OrderID: id, Scope: scope})
		if errors.Is(err, query.ErrOrderNotFound) {
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOrderNotFound, "")
			return
		}
		if err != nil {
			internal(w, log, r, "list payments", err)
			return
		}
		page := pagination.FirstPage(vs, size)
		out := ListPaymentsResponse{Payments: make([]PaymentDto, 0, len(page.Items)), HasMore: page.HasMore}
		for _, v := range page.Items {
			out.Payments = append(out.Payments, paymentToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func handleRecordPayment(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantOrder(w, r)
		if !ok {
			return
		}
		var req RecordPaymentRequest
		if !decode(w, r, &req) {
			return
		}
		if !requireOrderInScope(w, log, r, a, tid, id, "record payment") {
			return
		}
		paidOn, ok := parseDate(w, "paid_on", req.PaidOn)
		if !ok {
			return
		}
		res, err := a.Commands.RecordPayment.Handle(r.Context(), command.RecordPaymentCommand{
			TenantID: tid, OrderID: id, Kind: req.Kind, Method: req.Method, AmountPaise: req.AmountPaise,
			ExternalReference: req.ExternalReference, Notes: req.Notes, PaidOn: paidOn, RecordedByMembership: actor,
		})
		var field *command.FieldError
		switch {
		case err == nil:
			answerOrderChildWrite(w, log, r, a, tid, id, "record payment", http.StatusCreated,
				RecordPaymentResponse{PaymentID: res.PaymentID.String()})
		case errors.Is(err, order.ErrNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOrderNotFound, "")
		case errors.Is(err, payment.ErrAlreadyExistsForExternalReference):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodePaymentConflict, "")
		case errors.Is(err, creditapplication.ErrExceedsCredit):
			// a refund past the invoice's credit not yet applied, or past the money paid on an order never invoiced
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeExceedsCredit, "the refund is more than the order's credit not yet applied")
		case errors.Is(err, receivable.ErrOpening):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeReceivableOpening, receivable.ErrOpening.Error())
		case errors.Is(err, textlimit.ErrInvalid):
			te, _ := textlimit.Of(err)
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
		case errors.As(err, &field):
			httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{field.Field: {field.Reason}})
		case errors.Is(err, payment.ErrChequeUseRegister):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeChequeUseRegister, "log the cheque with POST /orders/cheques: it becomes a payment when it clears")
		case errors.Is(err, payment.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation, err.Error())
		default:
			internal(w, log, r, "record payment", err)
		}
	})
}

// handleReverseRefund is POST /orders/orders/{orderId}/payments/{paymentId}/reversals {reason}: a refund recorded by
// mistake is taken back by a second payment row.
func handleReverseRefund(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantOrder(w, r)
		if !ok {
			return
		}
		paymentID, ok := httpanswer.PathID(w, r, "paymentId")
		if !ok {
			return
		}
		var req ReasonRequest
		if !decode(w, r, &req) {
			return
		}
		if !requireOrderInScope(w, log, r, a, tid, id, "reverse refund") {
			return
		}
		reversal, err := a.Commands.ReverseRefund.Handle(r.Context(), command.ReverseRefundCommand{
			TenantID: tid, OrderID: id, PaymentID: payment.ID(paymentID), Reason: req.Reason, By: actor,
		})
		if err != nil {
			mapCreditWrite(w, log, r, creditWrite{op: "reverse refund"}, err)
			return
		}
		answerOrderChildWrite(w, log, r, a, tid, id, "reverse refund", http.StatusCreated, RecordPaymentResponse{PaymentID: reversal.String()})
	})
}

// writeSeriesFull answers 409 number_series_full when the invoice or credit-note series has no number
// left this financial year that prints within 16 characters (Rule 46(b)); it reports whether it
// answered. Nothing was issued: the serial's transaction rolled back.
func writeSeriesFull(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, invoicenumber.ErrSeriesFull) {
		return false
	}
	httpanswer.WriteProblem(w, http.StatusConflict, errCodeNumberSeriesFull,
		"the series has no number left this financial year within 16 characters; a shorter prefix in the business rules leaves room for more")
	return true
}
