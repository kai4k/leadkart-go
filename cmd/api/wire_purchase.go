// purchase_wiring.go — the composition root of the Purchase module: its repositories and readers, the
// Inventory stock steps and the product and company questions it asks through bridges (modules never
// import each other), and the handlers built on them.
package main

import (
	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventorysellability "github.com/leadkart/leadkart-go/internal/inventory/app/sellability"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchaseapp "github.com/leadkart/leadkart-go/internal/purchase/app"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// wirePurchase wires the Purchase module. A goods receipt and a debit note are each ONE tenant
// transaction that also moves Inventory's stock (ADR 0072 shape): the two stock steps are Inventory's own
// commands, bound here, and every repository they call joins the transaction the handler opens. The
// supplier import lands on the suppliers' own keys (its route spends the bulk budget at the port); a zero
// importDeps (a fixture that imports nothing) leaves it unwired.
func wirePurchase(deps hostDeps, imports importDeps) purchaseapp.Application {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now
	suppliers := purchaseadapters.NewSupplierRepository(pool, tx)
	materials := purchaseadapters.NewMaterialRepository(pool, tx)
	orders := purchaseadapters.NewPurchaseOrderRepository(pool, tx)
	receipts := purchaseadapters.NewGoodsReceiptRepository(pool, tx)
	bills := purchaseadapters.NewBillRepository(pool, tx)
	payments := purchaseadapters.NewPaymentRepository(pool, tx)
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

	// Inventory's two steps, bound to Purchase's ports.
	products := inventoryadapters.NewProductRepository(pool, tx)
	batches := inventoryadapters.NewBatchRepository(pool, tx)
	movements := inventoryadapters.NewStockMovementRepository(pool, tx)
	policy := inventoryadapters.NewPolicyReplicaRepository(pool, tx)
	window := inventorysellability.NewResolver(policy, now)
	// the receipt and bill tolerances are the company's commerce policy (PUR-M4), read from Purchase's
	// own replica of it (ADR 0070 D6, addendum G4)
	limits := purchaseadapters.NewPolicyReplicaRepository(pool, tx)
	newBatchID := func() batch.ID { return batch.ID(ids.NewV7().String()) }
	newMovementID := func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) }
	stock := bridges.PurchaseStock{
		Receive: inventorycommand.NewReceivePurchasedStockHandler(products, batches, movements, window, now, newBatchID, newMovementID),
		Return:  inventorycommand.NewReturnStockToMakerHandler(batches, movements, window, now, newMovementID),
	}
	catalogue := bridges.PurchaseProducts{Products: products}
	company := bridges.PurchaseCompany{Tenants: identityadapters.NewTenantRepository(pool, tx)}

	newSupplierID := func() supplier.ID { return supplier.ID(ids.NewV7().String()) }
	newMaterialID := func() material.ID { return material.ID(ids.NewV7().String()) }
	newOrderID := func() purchaseorder.ID { return purchaseorder.ID(ids.NewV7().String()) }
	newReceiptID := func() goodsreceipt.ID { return goodsreceipt.ID(ids.NewV7().String()) }
	newBillID := func() bill.ID { return bill.ID(ids.NewV7().String()) }
	newPaymentID := func() payment.ID { return payment.ID(ids.NewV7().String()) }
	newNoteID := func() debitnote.ID { return debitnote.ID(ids.NewV7().String()) }
	newChallanID := func() jobwork.ID { return jobwork.ID(ids.NewV7().String()) }
	newLedgerID := func() string { return ids.NewV7().String() }

	app := purchaseapp.Application{
		Now: now,
		Commands: purchaseapp.Commands{
			CreateSupplier:      purchasecommand.NewCreateSupplierHandler(suppliers, now, newSupplierID),
			ChangeSupplier:      purchasecommand.NewChangeSupplierHandler(suppliers, now),
			CreateMaterial:      purchasecommand.NewCreateMaterialHandler(materials, now, newMaterialID),
			ChangeMaterial:      purchasecommand.NewChangeMaterialHandler(materials, now, newLedgerID),
			CreatePurchaseOrder: purchasecommand.NewCreatePurchaseOrderHandler(tx, orders, suppliers, catalogue, materials, numbers, now, newOrderID),
			ChangePurchaseOrder: purchasecommand.NewChangePurchaseOrderHandler(tx, orders, suppliers, catalogue, materials, now),
			PostGoodsReceipt:    purchasecommand.NewPostGoodsReceiptHandler(tx, receipts, orders, suppliers, materials, catalogue, stock, numbers, limits, now, newReceiptID, newLedgerID),
			PostBill:            purchasecommand.NewPostBillHandler(tx, bills, receipts, orders, suppliers, company, numbers, limits, now, newBillID),
			AcceptBillVariance:  purchasecommand.NewAcceptBillVarianceHandler(bills, now),
			RecordPayment:       purchasecommand.NewRecordPaymentHandler(tx, payments, bills, openingPayables, suppliers, paymentReader, numbers, now, newPaymentID),
			ApplyAdvance:        purchasecommand.NewApplyAdvanceHandler(tx, payments, bills, openingPayables, now),
			IssueDebitNote:      purchasecommand.NewIssueDebitNoteHandler(tx, notes, bills, receipts, suppliers, company, stock, numbers, now, newNoteID),
			RecordCreditNote:    purchasecommand.NewRecordCreditNoteHandler(notes, now),
			SendJobWork:         purchasecommand.NewSendJobWorkHandler(tx, challans, materials, suppliers, numbers, now, newChallanID, newLedgerID),
			ReceiveJobWork:      purchasecommand.NewReceiveJobWorkHandler(tx, challans, materials, receipts, now, newLedgerID),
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
			GetReceipt:            purchasequery.NewGetReceiptHandler(receipts, receiptReader, base),
			ListBills:             purchasequery.NewListBillsHandler(billReader),
			GetBill:               purchasequery.NewGetBillHandler(bills, base),
			ListPayables:          purchasequery.NewListPayablesHandler(billReader),
			PayablesAgeing:        purchasequery.NewPayablesAgeingHandler(billReader),
			ListPayments:          purchasequery.NewListPaymentsHandler(paymentReader),
			GetPayment:            purchasequery.NewGetPaymentHandler(payments, base),
			ListDebitNotes:        purchasequery.NewListDebitNotesHandler(noteReader),
			GetDebitNote:          purchasequery.NewGetDebitNoteHandler(notes, base),
			ListChallans:          purchasequery.NewListChallansHandler(jobWorkReader),
			GetChallan:            purchasequery.NewGetChallanHandler(challans, base),
			JobWorkBalances:       purchasequery.NewJobWorkBalancesHandler(jobWorkReader),
			Itc04:                 purchasequery.NewItc04Handler(jobWorkReader, company),
			Summary:               purchasequery.NewSummaryHandler(purchaseadapters.NewSummaryReader(base)),
			ReorderSuggestions: purchasequery.NewReorderSuggestionsHandler(bridges.PurchaseLowStock{Inventory: inventoryadapters.NewHomeFacts(pool, tx)},
				purchaseadapters.ReorderReader{Reader: base}),
		},
	}
	if imports.Ledger != nil { // else unwired: Purchase serves no import route (the ledger itself goes with Task X3)
		importSuppliers := purchasecommand.NewImportSuppliersHandler(tx, suppliers, bridges.UnboundHeldRows{},
			purchaseadapters.NewOutboxEnqueuer(), now, newSupplierID, ids.NewV7)
		app.Commands.ImportSuppliers = &importSuppliers
		importPayables := purchasecommand.NewImportOpeningPayableRowsHandler(tx, openingPayables, suppliers, bridges.UnboundHeldRows{},
			purchaseadapters.NewOutboxEnqueuer(), now, func() openingpayable.ID { return openingpayable.ID(ids.NewV7().String()) }, ids.NewV7)
		app.Commands.ImportOpeningPayables = &importPayables
	}
	return app
}
