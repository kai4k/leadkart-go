// wire_orders.go — the composition root of the Orders module (ADR 0063): its repositories, the
// questions it asks other modules through bridges, its handlers, and its workbook kinds
// (customer_accounts and opening_bills, ADR 0081).

package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/ids"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"

	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	inventorysellability "github.com/leadkart/leadkart-go/internal/inventory/app/sellability"

	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"

	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"

	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersdecide "github.com/leadkart/leadkart-go/internal/orders/app/decide"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// wireOrders wires the Orders module per ADR 0063 (BRD §6.4): the
// quote→order lifecycle, gapless FY invoice numbering, payments + credit
// notes. Saga subscribers (auto-invoice, consignment-created/delivered) live
// in cmd/worker.
// wireOrdersApprovalReads is Orders' discount and write-off request reads: the Orders routes and
// the Home's approvals window share them, so the queue the Home counts is the queue the box lists.
func wireOrdersApprovalReads(deps hostDeps) ordersquery.ApprovalReads {
	pool, tx := deps.Pool, deps.Tx
	deciders := ordersdecide.New(newProductionHierarchyReader(tx), ordersadapters.NewPolicyReplicaRepository(pool, tx))
	return ordersquery.NewApprovalReads(ordersadapters.NewApprovalRepository(pool, tx), deciders,
		bridges.MemberNames{Identity: adapters.NewHomeFacts(pool, tx)},
		ordersquery.WithCustomers(crmadapters.NewLeadDirectory(pool, tx)))
}

// wireOrders wires Orders; imports carries the per-row import kinds' shared pieces (the ledger, the
// budget), built once in main: a zero importDeps (a fixture that imports nothing) leaves the
// customer_accounts import unwired.
func wireOrders(deps hostDeps, imports importDeps) ordersapp.Application {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now
	quotations := ordersadapters.NewQuotationRepository(pool, tx)
	orders := ordersadapters.NewOrderRepository(pool, tx)
	invoices := ordersadapters.NewInvoiceRepository(pool, tx)
	creditNotes := ordersadapters.NewCreditNoteRepository(pool, tx)
	payments := ordersadapters.NewPaymentRepository(pool, tx)
	openingReceivables := ordersadapters.NewOpeningReceivableRepository(pool, tx)
	allocator := ordersadapters.NewInvoiceNumberAllocator(pool)
	documentNumbers := ordersadapters.NewDocumentNumberAllocator(pool)
	// the customer's name and phone on every order and quotation, and the customer-name search, come
	// from CRM's lead directory (Orders keeps only the lead id)
	customers := ordersquery.WithCustomers(crmadapters.NewLeadDirectory(pool, tx))
	businessDay := ordersquery.WithPolicy(ordersadapters.NewPolicyReplicaRepository(pool, tx)) // placed_from / placed_to in the company's day
	enqueuer := ordersadapters.NewOutboxEnqueuer()
	// Inventory knows which batches an order holds and when they expire; this module
	// cannot read its schema, so the composition root binds the pack gate to an
	// Inventory query judged on the company business day.
	heldStock := inventoryadapters.NewStockMovementRepository(pool, tx)
	stockGuard := bridges.HeldStockExpiry{Held: inventoryquery.NewOrderHoldExpiryHandler(
		heldStock, inventorysellability.NewResolver(inventoryadapters.NewPolicyReplicaRepository(pool, tx), now))}
	newQuotationID := func() quotation.ID { return quotation.ID(ids.NewV7().String()) }
	newOrderID := func() order.ID { return order.ID(ids.NewV7().String()) }
	newInvoiceID := func() invoice.ID { return invoice.ID(ids.NewV7().String()) }
	newCreditNoteID := func() creditnote.ID { return creditnote.ID(ids.NewV7().String()) }
	newPaymentID := func() payment.ID { return payment.ID(ids.NewV7().String()) }
	newRowID := func() string { return ids.NewV7().String() }
	receivables := ordersadapters.NewReceivableStore(pool, tx)
	cheques := ordersadapters.NewChequeRepository(pool, tx)
	newChequeID := func() cheque.ID { return cheque.ID(ids.NewV7().String()) }
	policyReplica := ordersadapters.NewPolicyReplicaRepository(pool, tx)
	customerAccounts := ordersadapters.NewCustomerAccountRepository(pool, tx)
	depositSlips := ordersadapters.NewDepositSlipRepository(pool, tx)
	standardTerms := orderscommand.NewStandardTerms(customerAccounts, policyReplica)
	// Company settings own the bank accounts a slip is paid into; Orders cannot read that schema, so the
	// composition root binds the port to the company settings query.
	bankAccountQuery := companysettingsquery.NewGetBankAccountHandler(companysettingsadapters.NewBankAccountRepository(pool, tx))
	clearCheque := orderscommand.NewClearChequeHandler(tx, cheques, payments, orders, policyReplica, now, newPaymentID)

	// Which orders a caller sees follows the lead's assignee and the reporting hierarchy
	// (leadscope, ADR 0075); both live in other modules, so the composition root answers them.
	leadAssignments := newCrmLeadAssignments(pool, tx)
	team := newProductionHierarchyReader(tx)

	// Price integrity: every price on a quotation line comes from Inventory's product master.
	prices := bridges.CatalogPrices{Prices: inventoryquery.NewProductPricesHandler(inventoryadapters.NewProductReader(pool, tx),
		inventorysellability.NewResolver(inventoryadapters.NewPolicyReplicaRepository(pool, tx), now))}
	approvals := ordersadapters.NewApprovalRepository(pool, tx)
	writeOffs := ordersadapters.NewWriteOffRepository(pool, tx)
	balances := ordersadapters.NewReceivableBalances(pool, tx)
	deciders := ordersdecide.New(team, policyReplica)
	approvalReads := wireOrdersApprovalReads(deps)
	newApprovalID := func() approval.ID { return approval.ID(ids.NewV7().String()) }
	newWriteOffID := func() writeoff.ID { return writeoff.ID(ids.NewV7().String()) }

	// Sales targets: the tree's people are Identity's and the product names Inventory's, so the
	// composition root binds them; the business day (which month is past) is the company's policy.
	targetReader := ordersadapters.NewTargetReader(pool, tx)
	people, products := newTargetPeople(pool, tx), targetProducts{tx: tx}
	businessOffset := func(ctx context.Context, tenantID tenant.ID) (int, error) {
		v, err := policyReplica.ReadPolicy(ctx, tenantID)
		if err != nil {
			return 0, fmt.Errorf("read policy: %w", err)
		}
		return v.Policy.Expiry.BusinessDayUTCOffsetMinutes, nil
	}

	// a quotation is taxed between the company's state (Identity: its GSTIN) and the customer lead's
	// (CRM: the state on the lead), read when each revision is made (PUR-I26)
	supplyStates := bridges.SupplyStates{Tenants: adapters.NewTenantRepository(pool, tx), Tx: tx}
	// an invoice is issued only on held batches with an MRP, by a company with its GSTIN and state, to a
	// customer with a state, as each is recorded when it is issued (an imported record may lack one)
	invoiceGuards := orderscommand.InvoiceOrderDeps{
		Stock: stockGuard, MRP: bridges.HeldStockMRP{Held: inventoryquery.NewOrderHoldMRPHandler(heldStock)},
		Parties: supplyStates, Terms: ordersadapters.NewPolicyReplicaRepository(pool, tx),
	}
	// an order confirmed past a credit hold names its overrider (Identity's member directory, RCV-M27)
	overriders := ordersquery.WithMemberNames(bridges.MemberNames{Identity: adapters.NewHomeFacts(pool, tx)})

	ordersApp := ordersapp.Application{
		LeadTeam: team,
		Leads:    leadAssignments,
		Commands: ordersapp.Commands{
			CreateQuotation:         orderscommand.NewCreateQuotationHandler(tx, quotations, documentNumbers, prices, policyReplica, supplyStates, standardTerms, now, newQuotationID),
			ReviseQuotation:         orderscommand.NewReviseQuotationHandler(tx, quotations, approvals, prices, policyReplica, supplyStates, standardTerms, now),
			ApproveQuotation:        orderscommand.NewApproveQuotationHandler(tx, quotations, orders, approvals, documentNumbers, policyReplica, leadAssignments, now, newOrderID),
			RejectQuotation:         orderscommand.NewRejectQuotationHandler(tx, quotations, approvals, now),
			RequestDiscountApproval: orderscommand.NewRequestDiscountApprovalHandler(tx, quotations, approvals, policyReplica, now, newApprovalID),
			PostWriteOff: orderscommand.NewPostWriteOffHandler(tx, orders, writeOffs, approvals, balances, documentNumbers, policyReplica, now,
				newWriteOffID, newApprovalID),
			DecideApproval:     orderscommand.NewDecideApprovalHandler(tx, approvals, deciders, orders, writeOffs, balances, documentNumbers, now, newWriteOffID),
			RecordTokenPayment: orderscommand.NewRecordTokenPaymentHandler(tx, orders, payments, now, newPaymentID),
			ConfirmOrder:       orderscommand.NewConfirmOrderHandler(tx, orders, quotations, payments, enqueuer, customerAccounts, customerAccounts, policyReplica, now),
			PackOrder:          orderscommand.NewPackOrderHandler(tx, orders, enqueuer, stockGuard, now),
			InvoiceOrder:       orderscommand.NewInvoiceOrderHandler(tx, orders, invoices, allocator, invoiceGuards, now, newInvoiceID),
			AttachConsignment:  orderscommand.NewAttachConsignmentHandler(orders),
			MarkOrderDelivered: orderscommand.NewMarkOrderDeliveredHandler(orders, now),
			CompleteOrder:      orderscommand.NewCompleteOrderHandler(orders, now),
			CancelOrder:        orderscommand.NewCancelOrderHandler(orders, now),
			RecordPayment:      orderscommand.NewRecordPaymentHandler(orders, openingReceivables, payments, now, newPaymentID),
			MintCreditNote:     orderscommand.NewMintCreditNoteHandler(tx, creditNotes, invoices, orders, allocator, now, newCreditNoteID),
			SetTargets:         orderscommand.NewSetTargetsHandler(tx, ordersadapters.NewTargetPlanRepository(pool, tx), people, products, businessOffset, now),
			ChangeDueDate:      orderscommand.NewChangeDueDateHandler(tx, receivables, policyReplica, now, newRowID),
			LogReminder:        orderscommand.NewLogReminderHandler(tx, receivables, now, newRowID),
			SetCustomerAccount: orderscommand.NewSetCustomerAccountHandler(tx, customerAccounts, now),

			RecordCheque:         orderscommand.NewRecordChequeHandler(cheques, orders, policyReplica, now, newChequeID),
			RecordChequeSeries:   orderscommand.NewRecordChequeSeriesHandler(tx, cheques, orders, policyReplica, now, newChequeID),
			SetChequeAllocations: orderscommand.NewSetChequeAllocationsHandler(tx, cheques, payments, orders, policyReplica, now, newPaymentID),
			DepositCheque:        orderscommand.NewDepositChequeHandler(tx, cheques, depositSlips, policyReplica, now),
			ClearCheque:          clearCheque,
			BounceCheque:         orderscommand.NewBounceChequeHandler(tx, cheques, payments, orders, policyReplica, now, newPaymentID),
			RepresentCheque:      orderscommand.NewRepresentChequeHandler(cheques, policyReplica, now),
			ReturnCheque:         orderscommand.NewReturnChequeHandler(tx, cheques, depositSlips, policyReplica, now),
			ChequeNotice:         orderscommand.NewChequeNoticeHandler(cheques, policyReplica, now),
			FileChequeComplaint:  orderscommand.NewFileChequeComplaintHandler(cheques, policyReplica, now),
			SettleCheque:         orderscommand.NewSettleChequeHandler(cheques, policyReplica, now),

			CreateDepositSlip:     orderscommand.NewCreateDepositSlipHandler(tx, depositSlips, cheques, bridges.BankAccount{Get: bankAccountQuery}, documentNumbers, now, func() depositslip.ID { return depositslip.ID(ids.NewV7().String()) }),
			SetDepositSlipCheques: orderscommand.NewSetDepositSlipChequesHandler(tx, depositSlips, cheques, now),
			DepositSlip:           orderscommand.NewDepositSlipHandler(tx, depositSlips, cheques, policyReplica, now),
			ClearDepositSlip:      orderscommand.NewClearDepositSlipHandler(tx, depositSlips, clearCheque),
		},
		Queries: ordersapp.Queries{
			GetOrder:                 ordersquery.NewGetOrderHandler(orders, leadAssignments, customers, overriders),
			ListOrdersPage:           ordersquery.NewListOrdersPageHandler(ordersadapters.NewOrderReader(pool, tx), leadAssignments, customers, businessDay, overriders, ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), slog.Default())),
			ListQuotationsPage:       ordersquery.NewListQuotationsPageHandler(ordersadapters.NewQuotationReader(pool, tx), leadAssignments, customers, businessDay, ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), slog.Default())),
			GetQuotation:             ordersquery.NewGetQuotationHandler(quotations, leadAssignments, customers),
			GetInvoiceByOrder:        ordersquery.NewGetInvoiceByOrderHandler(orders, invoices, leadAssignments),
			ListPaymentsByOrder:      ordersquery.NewListPaymentsByOrderHandler(orders, payments, leadAssignments),
			ListCreditNotesByOrder:   ordersquery.NewListCreditNotesByOrderHandler(orders, invoices, creditNotes, leadAssignments),
			GetPolicy:                ordersquery.NewGetPolicyHandler(ordersadapters.NewPolicyReplicaRepository(pool, tx)),
			ListApprovals:            ordersquery.NewListApprovalsHandler(approvalReads),
			GetApproval:              ordersquery.NewGetApprovalHandler(approvalReads),
			OldestDecidableApprovals: ordersquery.NewOldestDecidableApprovalsHandler(approvalReads),
			QuotationDiscount:        ordersquery.NewQuotationDiscountHandler(approvalReads),
			PricingRules:             ordersquery.NewPricingRulesHandler(approvalReads),
			OrderReceivable:          ordersquery.NewOrderReceivableHandler(balances),
			ListWriteOffsByOrder:     ordersquery.NewListWriteOffsByOrderHandler(orders, writeOffs, leadAssignments),
			GetTargets:               ordersquery.NewGetTargetsHandler(targetReader, people, products, policyReplica, now),
			GetTargetHistory:         ordersquery.NewGetTargetHistoryHandler(targetReader, people, products),
			ListReceivables:          ordersquery.NewListReceivablesPageHandler(receivables, leadAssignments, customers, businessDay, ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), slog.Default())),
			GetReceivable:            ordersquery.NewGetReceivableHandler(receivables, leadAssignments, customers, businessDay),
			GetOpeningReceivable:     ordersquery.NewGetOpeningReceivableHandler(openingReceivables, receivables, payments, leadAssignments, customers, businessDay),
			ListCheques:              ordersquery.NewListChequesPageHandler(cheques, leadAssignments, customers, businessDay, ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), slog.Default())),
			GetCheque:                ordersquery.NewGetChequeHandler(cheques, cheques, leadAssignments, customers, businessDay),
			ListDepositSlips:         ordersquery.NewListDepositSlipsPageHandler(depositSlips),
			GetDepositSlip:           ordersquery.NewGetDepositSlipHandler(depositSlips, depositSlips),
			GetCustomerAccount:       ordersquery.NewGetCustomerAccountHandler(customerAccounts, customerAccounts, leadAssignments, customers, businessDay),
			ListCustomerAccounts:     ordersquery.NewListCustomerAccountsHandler(customerAccounts, leadAssignments, customers, businessDay),
		},
	}
	return withOrdersImports(ordersApp, pool, imports, now)
}

// withOrdersImports is orders with its workbook kinds wired (POST /api/v1/orders/customer-accounts/bulk
// and /api/v1/orders/opening-bills/bulk). Without the ledger or the budget it leaves orders as it is
// (the handlers nil, so no import route is served). now nil is time.Now.
func withOrdersImports(orders ordersapp.Application, pool *pgxpool.Pool, imports importDeps, now func() time.Time) ordersapp.Application {
	if imports.Ledger == nil || imports.Budget == nil {
		return orders
	}
	if now == nil {
		now = time.Now
	}
	tx := pg.NewTransactor(pool)
	orders = withCustomerAccountsImport(orders, pool, tx, imports, now)
	return withOpeningBillsImport(orders, pool, tx, imports, now)
}

// withCustomerAccountsImport wires the customer_accounts kind: the customers land as CRM leads through
// the bridge, in the chunk's transaction, with their accounts and the ledger's steps.
func withCustomerAccountsImport(orders ordersapp.Application, pool *pgxpool.Pool, tx *pg.Transactor, imports importDeps, now func() time.Time) ordersapp.Application {
	leads := crmadapters.NewCrmLeadRepository(pool, tx)
	h := orderscommand.NewImportCustomerAccountsHandler(tx,
		bridges.CustomerLeads{Phones: crmquery.NewLeadsByPhoneHandler(leads), Import: crmcommand.NewImportCustomerLeadsHandler(leads, now)},
		ordersadapters.NewCustomerAccountRepository(pool, tx), imports.Ledger, ordersadapters.NewOutboxEnqueuer(), imports.Budget, now,
		func() string { return ids.NewV7().String() }, ids.NewV7)
	orders.Commands.ImportCustomerAccounts = &h
	return orders
}

// withOpeningBillsImport wires the opening_bills kind: customers' open bills land as Orders opening
// receivables, suppliers' as Purchase opening payables through the bridge, in the chunk's transaction
// with the ledger's steps. A missing due date is worked out from the customer account's terms (else the
// company default, from Orders' policy replica) or the supplier's.
func withOpeningBillsImport(orders ordersapp.Application, pool *pgxpool.Pool, tx *pg.Transactor, imports importDeps, now func() time.Time) ordersapp.Application {
	openingPayables := purchaseadapters.NewOpeningPayableRepository(pool, tx)
	payables := bridges.OpeningPayables{
		Import: purchasecommand.NewImportOpeningPayablesHandler(openingPayables, now,
			func() openingpayable.ID { return openingpayable.ID(ids.NewV7().String()) }),
		Terms:  purchasequery.NewSupplierTermsHandler(purchaseadapters.NewReader(pool, tx)),
		Posted: purchasequery.NewOpeningPayableIDsHandler(openingPayables),
	}
	h := orderscommand.NewImportOpeningBillsHandler(tx, ordersadapters.NewOpeningReceivableRepository(pool, tx),
		ordersadapters.NewCustomerAccountRepository(pool, tx), ordersadapters.NewPolicyReplicaRepository(pool, tx), payables,
		imports.Ledger, ordersadapters.NewOutboxEnqueuer(), imports.Budget, now,
		func() string { return ids.NewV7().String() }, ids.NewV7)
	orders.Commands.ImportOpeningBills = &h
	return orders
}
