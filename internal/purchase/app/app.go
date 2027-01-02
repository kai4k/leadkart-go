// Package app holds the Purchase Application facade, the mirror of internal/inventory/app per the TDL
// Wild Workouts layout: an Application{Commands, Queries} struct aggregates concrete handler structs.
// HTTP calls app.Commands.X.Handle(...) directly: no service interface, no mediator.
package app

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// Application is the Purchase facade.
type Application struct {
	Commands Commands
	Queries  Queries
	// Now is the clock the HTTP layer reads for "today" (payables ageing, the summary). Nil is time.Now.
	Now func() time.Time
}

// Commands aggregates all Purchase command handlers.
type Commands struct {
	CreateSupplier command.CreateSupplierHandler
	ChangeSupplier command.ChangeSupplierHandler
	// ImportSuppliers lands a suppliers workbook chunk row by row (ADR 0081). Nil until the composition
	// root wires it (the record is its own claim; the chunk's event feeds the Import inbox): Purchase then
	// serves no import route.
	ImportSuppliers *command.ImportSuppliersHandler
	// ImportOpeningPayables lands an opening_payables workbook chunk row by row (design 2026-12-12 §4.3). Nil
	// until the composition root wires it: Purchase then serves no such route.
	ImportOpeningPayables *command.ImportOpeningPayablesHandler
	CreateMaterial        command.CreateMaterialHandler
	ChangeMaterial        command.ChangeMaterialHandler
	CreatePurchaseOrder   command.CreatePurchaseOrderHandler
	ChangePurchaseOrder   command.ChangePurchaseOrderHandler
	PostGoodsReceipt      command.PostGoodsReceiptHandler
	PostBill              command.PostBillHandler
	PreviewBill           command.PreviewBillHandler
	ReviseBill            command.ReviseBillHandler
	AcceptBillVariance    command.AcceptBillVarianceHandler
	CancelBill            command.CancelBillHandler
	RecordPayment         command.RecordPaymentHandler
	// ApplyCredit sets a supplier's credit (money on account, an opening credit, a debit note with no bill) against
	// its bills and opening bills.
	ApplyCredit command.ApplyCreditHandler
	// ApplyImportCredits applies an import's credits oldest first for every supplier, one transaction per supplier.
	ApplyImportCredits command.ApplyImportCreditsHandler
	// ReverseCreditApplication undoes one credit application with a reversing entry.
	ReverseCreditApplication command.ReverseCreditApplicationHandler
	// CancelPayment cancels a supplier payment entered by mistake, reversing its live applications.
	CancelPayment command.CancelPaymentHandler
	// FillOpeningPayableNumber fills the number of an opening bill imported without one, once.
	FillOpeningPayableNumber command.FillOpeningPayableNumberHandler
	// CancelOpeningPayable cancels an opening payable imported wrong.
	CancelOpeningPayable command.CancelOpeningPayableHandler
	IssueDebitNote       command.IssueDebitNoteHandler
	// ResendStockRequest sends a pending receipt's or debit note's request to Inventory again ("Try again").
	ResendStockRequest command.ResendStockRequestHandler
	// CancelGoodsReceipt starts cancelling a received receipt; ResendReceiptCancel is its "Try again".
	// AbandonStockRequest stops waiting for Inventory: it refuses the request unless it already decided it.
	AbandonStockRequest command.AbandonStockRequestHandler
	// CancelDebitNote cancels an issued debit note entered wrongly, giving back what it took off its bill.
	CancelDebitNote      command.CancelDebitNoteHandler
	CancelGoodsReceipt   command.CancelGoodsReceiptHandler
	ResendReceiptCancel  command.ResendReceiptCancelHandler
	RecordCreditNote     command.RecordCreditNoteHandler
	SendJobWork          command.SendJobWorkHandler
	ReceiveJobWork       command.ReceiveJobWorkHandler
	CancelJobWork        command.CancelJobWorkHandler
	CancelJobWorkReceipt command.CancelJobWorkReceiptHandler
}

// Queries aggregates all Purchase query handlers.
type Queries struct {
	ListSuppliers         query.ListSuppliersHandler
	SupplierOptions       query.SupplierOptionsHandler
	GetSupplier           query.GetSupplierHandler
	SupplierStatement     query.SupplierStatementHandler
	ListMaterials         query.ListMaterialsHandler
	MaterialOptions       query.MaterialOptionsHandler
	GetMaterial           query.GetMaterialHandler
	ListMaterialMovements query.ListMaterialMovementsHandler
	ListOrders            query.ListOrdersHandler
	GetOrder              query.GetOrderHandler
	ListReceipts          query.ListReceiptsHandler
	GetReceipt            query.GetReceiptHandler
	ListBills             query.ListBillsHandler
	GetBill               query.GetBillHandler
	ListPayables          query.ListPayablesHandler
	PayablesAgeing        query.PayablesAgeingHandler
	PurchaseRegister      query.PurchaseRegisterHandler
	PurchaseLines         query.PurchaseLinesHandler
	ITCSummary            query.CreditSummaryHandler
	MSMEOutstanding       query.MSMEOutstandingHandler
	ListPayments          query.ListPaymentsHandler
	GetPayment            query.GetPaymentHandler
	// ListCreditApplications lists a supplier's, a source's or a target's credit applications and reversals.
	ListCreditApplications query.ListCreditApplicationsHandler
	// GetSupplierCredits reads what stands to the company's credit with a supplier, to apply.
	GetSupplierCredits query.GetSupplierCreditsHandler
	// ImportCreditPreview is an import's credits proposed oldest first per supplier (apply credit 3).
	ImportCreditPreview query.ImportCreditPreviewHandler
	// GetOpeningPayable reads one opening payable (what the company owed a supplier at the cut-over).
	GetOpeningPayable  query.GetOpeningPayableHandler
	ListDebitNotes     query.ListDebitNotesHandler
	GetDebitNote       query.GetDebitNoteHandler
	ListChallans       query.ListChallansHandler
	GetChallan         query.GetChallanHandler
	JobWorkBalances    query.JobWorkBalancesHandler
	Itc04              query.Itc04Handler
	Summary            query.SummaryHandler
	ReorderSuggestions query.ReorderSuggestionsHandler
}
