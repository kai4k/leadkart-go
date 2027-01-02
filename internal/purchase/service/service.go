// Package service is the composition root of the Purchase module (TDL, ADR 0062): it builds Purchase's
// repositories, readers, handlers and saga subscribers, and takes what Purchase asks of other modules as
// interfaces Purchase owns. The hosts pass the real bridges; a component test passes fakes. No business logic.
package service

import (
	"log/slog"
	"slices"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchaseapp "github.com/leadkart/leadkart-go/internal/purchase/app"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	purchasesubscribers "github.com/leadkart/leadkart-go/internal/purchase/ports/subscribers"
)

// Company answers the company's GST particulars (company settings).
type Company interface {
	purchasecommand.CompanyStateResolver
	purchasequery.CompanyStateReader
}

// Neighbours is everything Purchase asks of other modules.
type Neighbours struct {
	Products   purchasecommand.ProductFinder    // Inventory: the product master
	Judge      purchasecommand.ReceiptAssessor  // Inventory: whether a receipt's lines can be stocked
	Quarantine purchasecommand.QuarantineReader // Inventory: the units a batch holds in quarantine
	LowStock   purchasequery.LowStockReader     // Inventory: products below their reorder level
	Company    Company                          // Company settings
	Seller     purchasecommand.SellerReader     // Identity and Company settings: the company as it prints
	Members    purchasequery.MemberNamer        // Identity: the member directory
	HeldRows   purchasecommand.HeldRowReader    // the Import inbox
	Log        *slog.Logger
}

// NewApplication builds Purchase. A goods receipt and a debit note that returns goods are sagas (design
// X4E): each is saved Pending and Inventory answers by event ([NewSubscribers] applies the answer); this side
// asks Inventory only to judge a receipt's lines and to read a batch's quarantine, through the neighbours.
// The supplier import lands on the suppliers' own keys (its route spends the bulk budget at the port).
func NewApplication(pool *pgxpool.Pool, tx *pg.Transactor, now func() time.Time, n Neighbours) purchaseapp.Application {
	suppliers := purchaseadapters.NewSupplierRepository(pool, tx)
	materials := purchaseadapters.NewMaterialRepository(pool, tx)
	materialLock := purchaseadapters.NewMaterialLock(pool)
	orders := purchaseadapters.NewPurchaseOrderRepository(pool, tx)
	receipts := purchaseadapters.NewGoodsReceiptRepository(pool, tx)
	bills := purchaseadapters.NewBillRepository(pool, tx)
	payments := purchaseadapters.NewPaymentRepository(pool, tx)
	creditApplications := purchaseadapters.NewCreditApplicationRepository(pool, tx)
	openingPayables := purchaseadapters.NewOpeningPayableRepository(pool, tx)
	notes := purchaseadapters.NewDebitNoteRepository(pool, tx)
	challans := purchaseadapters.NewJobWorkRepository(pool, tx)
	numbers := purchaseadapters.NewDocumentNumberAllocator(pool)

	base := purchaseadapters.NewReader(pool, tx)
	supplierReader := purchaseadapters.SupplierReader{Reader: base}
	materialReader := purchaseadapters.MaterialReader{Reader: base}
	orderReader := purchaseadapters.OrderReader{Reader: base}
	receiptReader := purchaseadapters.ReceiptReader{Reader: base}
	billReader := purchaseadapters.BillReader{Reader: base}
	paymentReader := purchaseadapters.PaymentReader{Reader: base}
	noteReader := purchaseadapters.DebitNoteReader{Reader: base}
	jobWorkReader := purchaseadapters.JobWorkReader{Reader: base}
	statementReader := purchaseadapters.StatementReader{Reader: base}
	creditReader := purchaseadapters.CreditReader{Reader: base}

	// what Purchase asks Inventory, bound to Purchase's ports: the catalogue, the judgement of a receipt's lines before it
	// is posted, and the units a batch holds in quarantine. The stock itself moves by event (design X4E).
	// the receipt and bill tolerances are the company's commerce policy (PUR-M4), read from Purchase's
	// own replica of it (ADR 0070 D6, addendum G4)
	limits := purchaseadapters.NewPolicyReplicaRepository(pool, tx)
	judge, quarantine, catalogue, company := n.Judge, n.Quarantine, n.Products, n.Company

	newSupplierID := func() supplier.ID { return supplier.ID(ids.NewV7().String()) }
	newMaterialID := func() material.ID { return material.ID(ids.NewV7().String()) }
	newOrderID := func() purchaseorder.ID { return purchaseorder.ID(ids.NewV7().String()) }
	newReceiptID := func() goodsreceipt.ID { return goodsreceipt.ID(ids.NewV7().String()) }
	newBillID := func() bill.ID { return bill.ID(ids.NewV7().String()) }
	newPaymentID := func() payment.ID { return payment.ID(ids.NewV7().String()) }
	newNoteID := func() debitnote.ID { return debitnote.ID(ids.NewV7().String()) }
	newApplicationID := func() creditapplication.ID { return creditapplication.ID(ids.NewV7().String()) }
	newChallanID := func() jobwork.ID { return jobwork.ID(ids.NewV7().String()) }
	// the supplier's money lock: every write of a supplier's money takes it, and only it (owner 2026-12-15)
	money := purchaseadapters.NewSupplierMoneyLock(pool)
	parties := purchaseadapters.NewTargetPartyReader(pool, tx) // a credit write's targets: their suppliers before any lock, a payment's balances under it
	newLedgerID := func() string { return ids.NewV7().String() }
	applyCredit := purchasecommand.NewApplyCreditHandler(tx, money, parties, creditApplications, payments, bills, openingPayables, notes, now, newApplicationID)
	importCredits := purchaseadapters.NewImportCredits(pool, tx)

	cancelDeps := purchasecommand.ReceiptCancelDeps{UoW: tx, Lock: materialLock, Receipts: receipts, Orders: orders, Materials: materials, Now: now, NewID: newLedgerID}

	app := purchaseapp.Application{
		Now: now,
		Commands: purchaseapp.Commands{
			CreateSupplier:           purchasecommand.NewCreateSupplierHandler(suppliers, now, newSupplierID),
			ChangeSupplier:           purchasecommand.NewChangeSupplierHandler(suppliers, now),
			CreateMaterial:           purchasecommand.NewCreateMaterialHandler(materials, now, newMaterialID),
			ChangeMaterial:           purchasecommand.NewChangeMaterialHandler(tx, materialLock, materials, now, newLedgerID),
			CreatePurchaseOrder:      purchasecommand.NewCreatePurchaseOrderHandler(tx, orders, suppliers, catalogue, materials, numbers, now, newOrderID),
			ChangePurchaseOrder:      purchasecommand.NewChangePurchaseOrderHandler(tx, orders, suppliers, catalogue, materials, n.Seller, now),
			PostGoodsReceipt:         purchasecommand.NewPostGoodsReceiptHandler(tx, materialLock, receipts, orders, suppliers, materials, catalogue, judge, numbers, limits, now, newReceiptID, newLedgerID),
			PostBill:                 purchasecommand.NewPostBillHandler(tx, money, bills, openingPayables, notes, receipts, orders, suppliers, company, numbers, limits, now, newBillID),
			ReviseBill:               purchasecommand.NewReviseBillHandler(purchasecommand.NewPostBillHandler(tx, money, bills, openingPayables, notes, receipts, orders, suppliers, company, numbers, limits, now, newBillID)),
			PreviewBill:              purchasecommand.NewPreviewBillHandler(tx, receipts, suppliers, company, limits),
			AcceptBillVariance:       purchasecommand.NewAcceptBillVarianceHandler(bills, now),
			CancelBill:               purchasecommand.NewCancelBillHandler(tx, money, bills, notes, now),
			RecordPayment:            purchasecommand.NewRecordPaymentHandler(tx, money, parties, payments, creditApplications, bills, openingPayables, suppliers, paymentReader, numbers, now, newPaymentID, newApplicationID),
			ApplyCredit:              applyCredit,
			ApplyImportCredits:       purchasecommand.NewApplyImportCreditsHandler(applyCredit, importCredits, base, n.Log),
			ReverseCreditApplication: purchasecommand.NewReverseCreditApplicationHandler(tx, money, creditApplications, payments, bills, openingPayables, notes, now, newApplicationID),
			CancelPayment:            purchasecommand.NewCancelPaymentHandler(tx, money, creditApplications, payments, bills, openingPayables, now, newApplicationID),
			FillOpeningPayableNumber: purchasecommand.NewFillOpeningPayableNumberHandler(tx, money, openingPayables, bills, now),
			CancelOpeningPayable:     purchasecommand.NewCancelOpeningPayableHandler(tx, money, openingPayables, now),
			IssueDebitNote:           purchasecommand.NewIssueDebitNoteHandler(tx, money, notes, bills, receipts, suppliers, quarantine, numbers, n.Seller, now, newNoteID),
			RecordCreditNote:         purchasecommand.NewRecordCreditNoteHandler(notes, now),
			AbandonStockRequest:      purchasecommand.NewAbandonStockRequestHandler(receipts, notes, now),
			CancelDebitNote:          purchasecommand.NewCancelDebitNoteHandler(tx, money, notes, bills, now),
			ResendStockRequest:       purchasecommand.NewResendStockRequestHandler(receipts, notes, now),
			CancelGoodsReceipt:       purchasecommand.NewCancelGoodsReceiptHandler(cancelDeps, money, notes),
			ResendReceiptCancel:      purchasecommand.NewResendReceiptCancelHandler(receipts, now),
			SendJobWork:              purchasecommand.NewSendJobWorkHandler(tx, materialLock, challans, materials, suppliers, numbers, n.Seller, now, newChallanID, newLedgerID),
			ReceiveJobWork:           purchasecommand.NewReceiveJobWorkHandler(tx, materialLock, challans, materials, receipts, now, newLedgerID),
			CancelJobWork:            purchasecommand.NewCancelJobWorkHandler(tx, materialLock, challans, materials, now, newLedgerID),
			CancelJobWorkReceipt:     purchasecommand.NewCancelJobWorkReceiptHandler(tx, materialLock, challans, materials, now, newLedgerID),
		},
		Queries: purchaseapp.Queries{
			ListSuppliers:         purchasequery.NewListSuppliersHandler(supplierReader),
			SupplierOptions:       purchasequery.NewSupplierOptionsHandler(supplierReader),
			GetSupplier:           purchasequery.NewGetSupplierHandler(suppliers, supplierReader),
			SupplierStatement:     purchasequery.NewSupplierStatementHandler(suppliers, statementReader),
			ListMaterials:         purchasequery.NewListMaterialsHandler(materialReader),
			MaterialOptions:       purchasequery.NewMaterialOptionsHandler(materialReader),
			GetMaterial:           purchasequery.NewGetMaterialHandler(materials),
			ListMaterialMovements: purchasequery.NewListMaterialMovementsHandler(materials, materialReader),
			ListOrders:            purchasequery.NewListOrdersHandler(orderReader),
			GetOrder:              purchasequery.NewGetOrderHandler(orders, orderReader, base),
			ListReceipts:          purchasequery.NewListReceiptsHandler(receiptReader),
			GetReceipt:            purchasequery.NewGetReceiptHandler(receipts, receiptReader, base, n.Members, notes),
			ListBills:             purchasequery.NewListBillsHandler(billReader),
			GetBill:               purchasequery.NewGetBillHandler(bills, base, n.Members, base, notes),
			ListPayables:          purchasequery.NewListPayablesHandler(billReader),
			PayablesAgeing:        purchasequery.NewPayablesAgeingHandler(billReader),
			PurchaseRegister:      purchasequery.NewPurchaseRegisterHandler(base),
			PurchaseLines:         purchasequery.NewPurchaseLinesHandler(base),
			ITCSummary:            purchasequery.NewCreditSummaryHandler(base),
			MSMEOutstanding:       purchasequery.NewMSMEOutstandingHandler(base),
			ListPayments:          purchasequery.NewListPaymentsHandler(paymentReader),
			GetPayment:            purchasequery.NewGetPaymentHandler(payments, base),
			GetOpeningPayable:     purchasequery.NewGetOpeningPayableHandler(openingPayables, base),
			ListDebitNotes:        purchasequery.NewListDebitNotesHandler(noteReader),
			GetDebitNote:          purchasequery.NewGetDebitNoteHandler(notes, base),
			ListChallans:          purchasequery.NewListChallansHandler(jobWorkReader),
			GetChallan:            purchasequery.NewGetChallanHandler(challans, base),
			JobWorkBalances:       purchasequery.NewJobWorkBalancesHandler(jobWorkReader),
			Itc04:                 purchasequery.NewItc04Handler(jobWorkReader, company),
			Summary:               purchasequery.NewSummaryHandler(purchaseadapters.NewSummaryReader(base)),
			// the credit reads (apply-credit spec 2026-12-14)
			ListCreditApplications: purchasequery.NewListCreditApplicationsHandler(creditReader),
			GetSupplierCredits:     purchasequery.NewGetSupplierCreditsHandler(suppliers, creditReader),
			ImportCreditPreview:    purchasequery.NewImportCreditPreviewHandler(importCredits, base),
			ReorderSuggestions: purchasequery.NewReorderSuggestionsHandler(n.LowStock,
				purchaseadapters.ReorderReader{Reader: base}),
		},
	}
	importSuppliers, importPayables := imports(pool, tx, now, n.HeldRows)
	app.Commands.ImportSuppliers, app.Commands.ImportOpeningPayables = &importSuppliers, &importPayables
	return app
}

// NewSubscribers builds Purchase's event subscribers:
//
//	companysettings.policy_changed.v1 -> Purchase's replica of the commerce policy (ADR 0070 D6, addendum G4)
//	imports.held_rows_released.v1     -> the held rows of Purchase's kinds, retried
//	Inventory's stock answers         -> the pending goods receipt or debit note settled (design X4E)
//	purchase.goods_receipt_cancel_started.v1 and Inventory's answers -> the cancelling goods receipt
//	purchase.bill_cancelled.v1        -> the receipts it billed take the quantities back
func NewSubscribers(pool *pgxpool.Pool, tx *pg.Transactor, now func() time.Time, heldRows purchasecommand.HeldRowReader, log *slog.Logger) []cqrs.EventHandler {
	receipts := purchaseadapters.NewGoodsReceiptRepository(pool, tx)
	orders := purchaseadapters.NewPurchaseOrderRepository(pool, tx)
	materials := purchaseadapters.NewMaterialRepository(pool, tx)
	bills := purchaseadapters.NewBillRepository(pool, tx)
	notes := purchaseadapters.NewDebitNoteRepository(pool, tx)
	materialLock := purchaseadapters.NewMaterialLock(pool)
	money := purchaseadapters.NewSupplierMoneyLock(pool) // an answer that moves a supplier's money takes it first
	newLedgerID := func() string { return ids.NewV7().String() }
	suppliers, payables := imports(pool, tx, now, heldRows)

	policy := purchasesubscribers.NewPolicyChangedSubscriber(
		purchasecommand.NewApplyPolicyHandler(tx, purchaseadapters.NewPolicyReplicaRepository(pool, tx)), log)
	outcomes := purchasesubscribers.NewStockOutcomesSubscriber(
		purchasecommand.NewConfirmReceiptHandler(tx, materialLock, receipts, materials, now, newLedgerID),
		purchasecommand.NewFailReceiptHandler(tx, receipts, orders, now),
		purchasecommand.NewIssueDebitNoteOnReturnHandler(tx, money, notes, now),
		purchasecommand.NewFailDebitNoteHandler(tx, money, notes, bills, now))
	cancels := purchasesubscribers.NewReceiptCancelSubscriber(purchasecommand.ReceiptCancelDeps{UoW: tx, Lock: materialLock,
		Receipts: receipts, Orders: orders, Materials: materials, Now: now, NewID: newLedgerID})
	billCancelled := purchasesubscribers.NewBillCancelledSubscriber(purchasecommand.NewReleaseReceiptBillingHandler(receipts, now))

	return slices.Concat(purchasesubscribers.Handlers(policy),
		purchasesubscribers.HeldRowsReleasedHandlers(purchasesubscribers.NewHeldRowsReleasedSubscriber(suppliers, payables, log)),
		purchasesubscribers.StockOutcomeHandlers(outcomes), purchasesubscribers.BillCancelledHandlers(billCancelled),
		purchasesubscribers.ReceiptCancelHandlers(cancels))
}

func imports(pool *pgxpool.Pool, tx *pg.Transactor, now func() time.Time, heldRows purchasecommand.HeldRowReader) (purchasecommand.ImportSuppliersHandler, purchasecommand.ImportOpeningPayablesHandler) {
	suppliers := purchaseadapters.NewSupplierRepository(pool, tx)
	newSupplierID := func() supplier.ID { return supplier.ID(ids.NewV7().String()) }
	newPayableID := func() openingpayable.ID { return openingpayable.ID(ids.NewV7().String()) }
	return purchasecommand.NewImportSuppliersHandler(tx, suppliers, heldRows, purchaseadapters.NewOutboxEnqueuer(), now, newSupplierID, ids.NewV7),
		purchasecommand.NewImportOpeningPayablesHandler(tx, purchaseadapters.NewSupplierMoneyLock(pool), purchaseadapters.NewOpeningPayableRepository(pool, tx), purchaseadapters.NewBillRepository(pool, tx), suppliers, heldRows,
			purchaseadapters.NewOutboxEnqueuer(), now, newPayableID, ids.NewV7)
}
