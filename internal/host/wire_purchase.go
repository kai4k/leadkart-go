// purchase_wiring.go — the composition root of the Purchase module: its repositories and readers, the
// Inventory stock steps and the product and company questions it asks through bridges (modules never
// import each other), and the handlers built on them.
package host

import (
	"log/slog"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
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
)

// WirePurchase wires the Purchase module. A goods receipt and a debit note that returns goods are sagas (design
// X4E): each is saved Pending and Inventory answers by event (the worker applies the answer); this side asks
// Inventory only to judge a receipt's lines and to read a batch's quarantine, through bridges.
// The supplier import lands on the suppliers' own keys (its route spends the bulk budget at the port).
func WirePurchase(deps Deps) purchaseapp.Application {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now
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
	judge := bridges.NewPurchaseReceiptJudge(tx, now)
	quarantine := bridges.NewPurchaseQuarantine(tx, now)
	catalogue := bridges.NewPurchaseProducts(tx)
	company := bridges.NewPurchaseCompany(tx)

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
			ChangePurchaseOrder:      purchasecommand.NewChangePurchaseOrderHandler(tx, orders, suppliers, catalogue, materials, now),
			PostGoodsReceipt:         purchasecommand.NewPostGoodsReceiptHandler(tx, materialLock, receipts, orders, suppliers, materials, catalogue, judge, numbers, limits, now, newReceiptID, newLedgerID),
			PostBill:                 purchasecommand.NewPostBillHandler(tx, bills, receipts, orders, suppliers, company, numbers, limits, now, newBillID),
			PreviewBill:              purchasecommand.NewPreviewBillHandler(tx, receipts, suppliers, company, limits),
			AcceptBillVariance:       purchasecommand.NewAcceptBillVarianceHandler(bills, now),
			CancelBill:               purchasecommand.NewCancelBillHandler(tx, money, bills, now),
			RecordPayment:            purchasecommand.NewRecordPaymentHandler(tx, money, parties, payments, creditApplications, bills, openingPayables, suppliers, paymentReader, numbers, now, newPaymentID, newApplicationID),
			ApplyCredit:              applyCredit,
			ApplyImportCredits:       purchasecommand.NewApplyImportCreditsHandler(applyCredit, importCredits, base, slog.Default()),
			ReverseCreditApplication: purchasecommand.NewReverseCreditApplicationHandler(tx, money, creditApplications, payments, bills, openingPayables, notes, now, newApplicationID),
			CancelPayment:            purchasecommand.NewCancelPaymentHandler(tx, money, creditApplications, payments, bills, openingPayables, now, newApplicationID),
			FillOpeningPayableNumber: purchasecommand.NewFillOpeningPayableNumberHandler(openingPayables, now),
			IssueDebitNote:           purchasecommand.NewIssueDebitNoteHandler(tx, money, notes, bills, receipts, suppliers, company, quarantine, numbers, now, newNoteID),
			RecordCreditNote:         purchasecommand.NewRecordCreditNoteHandler(notes, now),
			ResendStockRequest:       purchasecommand.NewResendStockRequestHandler(receipts, notes, now),
			CancelGoodsReceipt:       purchasecommand.NewCancelGoodsReceiptHandler(cancelDeps),
			ResendReceiptCancel:      purchasecommand.NewResendReceiptCancelHandler(receipts, now),
			SendJobWork:              purchasecommand.NewSendJobWorkHandler(tx, materialLock, challans, materials, suppliers, numbers, now, newChallanID, newLedgerID),
			ReceiveJobWork:           purchasecommand.NewReceiveJobWorkHandler(tx, materialLock, challans, materials, receipts, now, newLedgerID),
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
			GetReceipt:            purchasequery.NewGetReceiptHandler(receipts, receiptReader, base, bridges.NewMemberNames(tx)),
			ListBills:             purchasequery.NewListBillsHandler(billReader),
			GetBill:               purchasequery.NewGetBillHandler(bills, base, bridges.NewMemberNames(tx), base),
			ListPayables:          purchasequery.NewListPayablesHandler(billReader),
			PayablesAgeing:        purchasequery.NewPayablesAgeingHandler(billReader),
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
			ReorderSuggestions: purchasequery.NewReorderSuggestionsHandler(bridges.NewPurchaseLowStock(tx),
				purchaseadapters.ReorderReader{Reader: base}),
		},
	}
	importSuppliers := purchasecommand.NewImportSuppliersHandler(tx, suppliers, deps.HeldRows,
		purchaseadapters.NewOutboxEnqueuer(), now, newSupplierID, ids.NewV7)
	app.Commands.ImportSuppliers = &importSuppliers
	importPayables := purchasecommand.NewImportOpeningPayablesHandler(tx, openingPayables, suppliers, deps.HeldRows,
		purchaseadapters.NewOutboxEnqueuer(), now, func() openingpayable.ID { return openingpayable.ID(ids.NewV7().String()) }, ids.NewV7)
	app.Commands.ImportOpeningPayables = &importPayables
	return app
}
