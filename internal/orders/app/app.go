// Package app holds the Orders module Application facade.
//
// TDL Wild Workouts layout: an Application{Commands, Queries} struct aggregates
// concrete handler structs as fields. HTTP + event subscribers call
// `app.Commands.X.Handle(...)` / `app.Queries.Y.Handle(...)` directly — no
// service interface, no mediator. The composition root (cmd/api + cmd/worker)
// builds the Application by wiring concrete adapters into each constructor.
package app

import (
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// Application is the Orders facade.
type Application struct {
	Commands Commands
	Queries  Queries
	// LeadTeam answers who reports to a member. The HTTP port needs it to resolve a
	// caller's team scope (leadscope, ADR 0075) before it calls the scoped queries.
	LeadTeam query.TeamReader
	// Leads answers which member a lead is assigned to. The HTTP port needs it to check
	// that a new quotation's lead is in the caller's scope (ADR 0076 W3).
	Leads query.LeadSource
}

// Commands aggregates all Orders command handlers (BRD §6.4 + ADR 0063 saga).
type Commands struct {
	CreateQuotation    command.CreateQuotationHandler
	ReviseQuotation    command.ReviseQuotationHandler
	ApproveQuotation   command.ApproveQuotationHandler
	RejectQuotation    command.RejectQuotationHandler
	ConfirmOrder       command.ConfirmOrderHandler
	PackOrder          command.PackOrderHandler
	InvoiceOrder       command.InvoiceOrderHandler
	AttachConsignment  command.AttachConsignmentHandler
	MarkOrderDelivered command.MarkOrderDeliveredHandler
	CompleteOrder      command.CompleteOrderHandler
	CancelOrder        command.CancelOrderHandler
	// ResendOrderCancellation, ResendTokenReceipt, ResendReceiptCancel and DismissReceiptEffect are "Try again" of a stalled cancellation, of a token
	// the order has not answered, of a receipt cancel the order has not answered, and the dismissal of a failed order step (ADR 0086 section 5).
	ResendOrderCancellation command.ResendOrderCancellationHandler
	// ResendStockRelease is "Try again" of a stock release Inventory has not answered (a return to quotation).
	ResendStockRelease command.ResendStockReleaseHandler
	// ResendRestock is "Try again" of returned goods Inventory has not answered.
	ResendRestock command.ResendRestockHandler
	// RetryReservation asks Inventory again for the stock of an order it answered short.
	RetryReservation    command.RetryReservationHandler
	ApplyShortageChoice command.ApplyShortageChoiceHandler
	// AmendOrder replaces the lines of an order not yet packed.
	AmendOrder           command.AmendOrderHandler
	ResendTokenReceipt   command.ResendTokenReceiptHandler
	ResendReceiptCancel  command.ResendReceiptCancelHandler
	DismissReceiptEffect command.DismissReceiptEffectHandler
	RecordPayment        command.RecordPaymentHandler
	// ReverseRefund takes back a refund recorded by mistake.
	ReverseRefund command.ReverseRefundHandler
	// RecordReceipt records customer money received, with or without bills (the rest an advance on account);
	// ApplyCredit sets a customer's credit (a receipt on account, an opening credit, an overpaid invoice) against the
	// customer's open bills. Both are money writes under the customer's money lock.
	RecordReceipt command.RecordReceiptHandler
	ApplyCredit   command.ApplyCreditHandler
	// ApplyImportCredits applies an import's credits oldest first for every customer, one transaction per customer.
	ApplyImportCredits command.ApplyImportCreditsHandler
	// ReverseCreditApplication undoes an application of credit with a reversing entry; CancelReceipt cancels a receipt
	// entered by mistake, with the person's choice for its order (the order applies it by event); RefundAdvance pays
	// money on a receipt's account back (RFD-0001) and ReverseAdvanceRefund undoes one. All are money writes under the
	// customer's money lock.
	ReverseCreditApplication command.ReverseCreditApplicationHandler
	CancelReceipt            command.CancelReceiptHandler
	RefundAdvance            command.RefundAdvanceHandler
	ReverseAdvanceRefund     command.ReverseAdvanceRefundHandler
	// FillOpeningReceivableNumber fills the number of an opening bill imported without one, once.
	FillOpeningReceivableNumber command.FillOpeningReceivableNumberHandler
	MintCreditNote              command.MintCreditNoteHandler
	// CancelOpeningReceivable cancels an opening receivable imported wrong.
	CancelOpeningReceivable command.CancelOpeningReceivableHandler
	MintOpeningCreditNote   command.MintOpeningCreditNoteHandler
	// SetTargets saves a month's sales-target plans (the grid).
	SetTargets command.SetTargetsHandler
	// RequestDiscountApproval asks for a quotation discount above the caller's limit.
	RequestDiscountApproval command.RequestDiscountApprovalHandler
	// PostWriteOff writes off an unpaid balance, or asks for it above the caller's limit.
	PostWriteOff command.PostWriteOffHandler
	// ReverseCreditNote takes a wrong credit note back with a customer debit note.
	ReverseCreditNote command.ReverseCreditNoteHandler
	// ResendCreditNoteReversal is "Try again" of a reversal Inventory has not answered; AbandonCreditNoteReversal stops waiting.
	ResendCreditNoteReversal  command.ResendCreditNoteReversalHandler
	AbandonCreditNoteReversal command.AbandonCreditNoteReversalHandler
	// ReverseWriteOff takes back a write-off posted by mistake.
	ReverseWriteOff command.ReverseWriteOffHandler
	// DecideApproval approves, rejects or withdraws a discount or write-off request.
	DecideApproval command.DecideApprovalHandler
	// BulkApprove approves a selection of requests, one decision each.
	BulkApprove command.BulkApproveHandler
	// ChangeDueDate moves an invoice's current due date, with a reason and a history row.
	ChangeDueDate command.ChangeDueDateHandler
	// LogReminder records a reminder sent to a customer about an invoice.
	LogReminder command.LogReminderHandler
	// SetCustomerAccount changes a customer's credit terms, limit and hold, with a history row.
	SetCustomerAccount command.SetCustomerAccountHandler
	// The cheque register (design cheque-deposits-design.md): a cheque is logged, allocated to the
	// orders it pays, deposited, then cleared (which writes the payments) or bounced.
	RecordCheque command.RecordChequeHandler
	// RecordChequeSeries logs several PDCs of one drawer in one transaction.
	RecordChequeSeries   command.RecordChequeSeriesHandler
	SetChequeAllocations command.SetChequeAllocationsHandler
	DepositCheque        command.DepositChequeHandler
	ClearCheque          command.ClearChequeHandler
	BounceCheque         command.BounceChequeHandler
	RepresentCheque      command.RepresentChequeHandler
	ReturnCheque         command.ReturnChequeHandler
	ChequeNotice         command.ChequeNoticeHandler
	FileChequeComplaint  command.FileChequeComplaintHandler
	SettleCheque         command.SettleChequeHandler
	// UndoChequeDeposit, UndoChequeClearance and UndoChequeSettlement take back a step recorded by mistake (PBI-87a).
	UndoChequeDeposit    command.UndoChequeDepositHandler
	UndoChequeClearance  command.UndoChequeClearanceHandler
	UndoChequeSettlement command.UndoChequeSettlementHandler
	// Deposit slips batch in-hand cheques for one company bank account: made, changed while draft,
	// deposited (every cheque on it goes to the bank) and cleared (every cheque but the excepted).
	CreateDepositSlip     command.CreateDepositSlipHandler
	SetDepositSlipCheques command.SetDepositSlipChequesHandler
	DepositSlip           command.DepositSlipHandler
	ClearDepositSlip      command.ClearDepositSlipHandler
	// ImportCustomerAccounts lands a customer_accounts workbook chunk row by row (ADR 0081): each row is
	// its CRM customer's credit account, carrying the row's source key. Nil until the composition root
	// wires it with its readers: Orders then serves no import route.
	ImportCustomerAccounts *command.ImportCustomerAccountsHandler
	// ImportOpeningReceivables lands an opening_receivables workbook chunk row by row (ADR 0081):
	// customers' open bills and opening differences, each carrying the row's source key. Nil until the
	// composition root wires it with its readers.
	ImportOpeningReceivables *command.ImportOpeningReceivablesHandler
	// CreateScheme, UpdateScheme and SetSchemeActive keep the x + y free schemes (PBI-25).
	CreateScheme    command.CreateSchemeHandler
	UpdateScheme    command.UpdateSchemeHandler
	SetSchemeActive command.SetSchemeActiveHandler
	// CreatePriceList and the three after it keep the price lists (PBI-60).
	CreatePriceList    command.CreatePriceListHandler
	UpdatePriceList    command.UpdatePriceListHandler
	SetPriceListItems  command.SetPriceListItemsHandler
	SetPriceListActive command.SetPriceListActiveHandler
}

// Queries aggregates all Orders query handlers.
type Queries struct {
	GetOrder           query.GetOrderHandler
	ListOrdersPage     query.ListOrdersPageHandler
	ListQuotationsPage query.ListQuotationsPageHandler
	GetQuotation       query.GetQuotationHandler
	GetInvoiceByOrder  query.GetInvoiceByOrderHandler
	// GetInvoice is one invoice by id; ListInvoices is the invoices list (design 1.12).
	GetInvoice          query.GetInvoiceHandler
	ListInvoices        query.ListInvoicesPageHandler
	ListPaymentsByOrder query.ListPaymentsByOrderHandler
	// ListCreditNotesByOrder is the credit notes of an order's invoice, oldest first (LB-9).
	ListCreditNotesByOrder query.ListCreditNotesByOrderHandler
	// GetCreditNote is one credit note by id.
	GetCreditNote query.GetCreditNoteHandler
	// GetPolicy reads the replica of the company commerce policy (ADR 0070).
	GetPolicy query.GetPolicyHandler
	// GetTargets is the sales-target board of a range of months: the caller's scope as a tree.
	GetTargets query.GetTargetsHandler
	// GetTargetHistory is the trail of one member-month's plan.
	GetTargetHistory query.GetTargetHistoryHandler
	// The discount and write-off request reads: a box, one request, the Home window and a
	// quotation's discount summary.
	ListApprovals            query.ListApprovalsHandler
	GetApproval              query.GetApprovalHandler
	OldestDecidableApprovals query.OldestDecidableApprovalsHandler
	QuotationDiscount        query.QuotationDiscountHandler
	// PricingRules is the caller's own pricing rules for the quote editor.
	PricingRules query.PricingRulesHandler
	// OrderReceivable is what an order's invoice owes, from the receivables projection.
	OrderReceivable query.OrderReceivableHandler
	// OrderToken is the money that pays an order's token (a token receipt and its earmark, or a cheque line).
	OrderToken query.OrderTokenHandler
	// OrderCancellation is a cancelled order's money and its settlement (apply credit plan 2 T10).
	OrderCancellation query.OrderCancellationHandler
	// OrderHeldMoney is the money an order holds that a cancel decides and the choices the cancel accepts (AC3b item 1).
	OrderHeldMoney query.OrderHeldMoneyHandler
	// ListReceipts is the receipts newest first and GetReceipt one receipt with its refunds and its cancel's order step;
	// OrderReceiptEffects is the order read's failed receipt-cancel steps; CreditRecordScope is the lead-scope probe of a
	// credit application's or an advance refund's reversal, CreditDocumentsScope the probe of the documents a receipt or
	// an apply sets against each other (apply credit plan 2 T13).
	ListReceipts         query.ListReceiptsPageHandler
	GetReceipt           query.GetReceiptHandler
	OrderReceiptEffects  query.OrderReceiptEffectsHandler
	CreditRecordScope    query.CreditRecordScopeHandler
	CreditDocumentsScope query.CreditDocumentsScopeHandler
	// ListCreditApplications is one customer's, source's or target's credit applications and reversals, newest first;
	// GetCustomerCredits is what stands to a customer's credit, oldest first (apply credit plan 2 T14).
	ListCreditApplications query.ListCreditApplicationsHandler
	GetCustomerCredits     query.GetCustomerCreditsHandler
	// SalesRegister is the issued invoices and credit notes of a period (W1 reports).
	SalesRegister query.SalesRegisterHandler
	// StandardReports is the sales and money reports (PBI-34).
	StandardReports query.StandardReports
	// Gstr1 is the company's outward return of a month or a quarter.
	Gstr1 query.Gstr1Handler
	// GetCustomerStatement is what a customer owes and why over a range (PBI-15).
	GetCustomerStatement query.GetCustomerStatementHandler
	// ImportCreditPreview is an import's credits proposed oldest first per customer (apply credit 3).
	ImportCreditPreview query.ImportCreditPreviewHandler
	// ListWriteOffsByOrder is an order's write-offs, oldest first.
	ListWriteOffsByOrder query.ListWriteOffsByOrderHandler
	// ListReceivables is what customers owe, oldest due date first; GetReceivable is one invoice's
	// row with its reminder log.
	ListReceivables query.ListReceivablesPageHandler
	GetReceivable   query.GetReceivableHandler
	// GetOpeningReceivable is one opening receivable (what a customer owed at the cut-over) with its payments.
	GetOpeningReceivable query.GetOpeningReceivableHandler
	// GetCustomerAccount is a customer's credit account with the exposure the gate judges it by.
	GetCustomerAccount query.GetCustomerAccountHandler
	// ListCustomerAccounts is the Payments > Customers list: who owes something or has an account,
	// longest overdue first, in the caller's lead scope.
	ListCustomerAccounts query.ListCustomerAccountsHandler
	// ListCheques is the register by list (to deposit, post-dated, in clearing, bounced, ...);
	// GetCheque is one cheque with its allocations, returns and derived Section 138 clock.
	ListCheques query.ListChequesPageHandler
	GetCheque   query.GetChequeHandler
	// ListDepositSlips is the slips newest first with their cheque count and total; GetDepositSlip is
	// one slip with the cheques a printed slip lists.
	ListDepositSlips query.ListDepositSlipsPageHandler
	GetDepositSlip   query.GetDepositSlipHandler
	// Schemes reads the free schemes: the list, one scheme and those that apply to a quotation.
	ListSchemes            query.ListSchemesHandler
	GetScheme              query.GetSchemeHandler
	UnknownSchemeCustomers query.UnknownSchemeCustomersHandler
	ApplicableSchemes      query.ApplicableSchemesHandler
	ApplicableRates        query.ApplicableRatesHandler
	ListPriceLists         query.ListPriceListsHandler
	GetPriceList           query.GetPriceListHandler
}
