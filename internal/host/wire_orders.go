// wire_orders.go — the composition root of the Orders module (ADR 0063): its repositories, the
// questions it asks other modules through bridges, its handlers, and its workbook kinds
// (customer_accounts and opening_receivables, wire_orders_imports.go, ADR 0081).

package host

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/ids"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/bridges"

	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"

	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"

	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"

	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/scheme"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// wireOrders wires the Orders module per ADR 0063 (BRD §6.4): the
// quote→order lifecycle, gapless FY invoice numbering, payments + credit
// notes. Saga subscribers (auto-invoice, consignment-created/delivered) live
// in cmd/worker.
// wireOrdersApprovalReads is Orders' discount and write-off request reads: the Orders routes and
// the Home's approvals window share them, so the queue the Home counts is the queue the box lists.
func wireOrdersApprovalReads(deps Deps) ordersquery.ApprovalReads {
	pool, tx := deps.Pool, deps.Tx
	team, policy := NewProductionHierarchyReader(tx), ordersadapters.NewPolicyReplicaRepository(pool, tx)
	return ordersquery.NewApprovalReads(ordersadapters.NewApprovalRepository(pool, tx), team, policy,
		bridges.NewMemberNames(tx),
		ordersquery.WithCustomers(crmadapters.NewLeadDirectory(pool, tx)))
}

// WireOrders wires Orders, its workbook kinds included ([withOrdersImports]).
func WireOrders(deps Deps) ordersapp.Application {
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
	crmDirectory := crmadapters.NewLeadDirectory(pool, tx)
	customers := ordersquery.WithCustomers(crmDirectory)
	businessDay := ordersquery.WithPolicy(ordersadapters.NewPolicyReplicaRepository(pool, tx)) // placed_from / placed_to in the company's day
	enqueuer := ordersadapters.NewOutboxEnqueuer()
	// Inventory knows which batches an order holds and when they expire; this module
	// cannot read its schema, so the composition root binds the pack gate to an
	// Inventory query judged on the company business day.
	heldStock := inventoryadapters.NewStockMovementRepository(pool, tx)
	stockGuard := bridges.HeldStockExpiry{Held: inventoryquery.NewOrderHoldExpiryHandler(
		heldStock, inventoryadapters.NewPolicyReplicaRepository(pool, tx), now)}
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
	receipts := ordersadapters.NewReceiptRepository(pool, tx)
	creditApplications := ordersadapters.NewCreditApplicationRepository(pool, tx)
	creditBalances := ordersadapters.NewCreditBalances(pool, tx)
	creditReader := ordersadapters.NewCreditReader(pool, tx)
	importCredits := ordersadapters.NewImportCredits(pool, tx)
	newReceiptID := func() receipt.ID { return receipt.ID(ids.NewV7().String()) }
	newCreditApplicationID := func() creditapplication.ID { return creditapplication.ID(ids.NewV7().String()) }
	// the token saga's money side, for "Try again" of a token held at its order's invoice (the invoice's own step, run again)
	tokenMoney := orderscommand.TokenMoney{Receipts: receipts, Applications: creditApplications, Balances: creditBalances, Invoices: invoices, Terms: policyReplica,
		Now: now, NewApplicationID: newCreditApplicationID}
	// the company's business day, as the ordinary apply reads it: the preview leaves out what the confirm cannot apply
	importBusinessDay := func(ctx context.Context, tid tenancy.ID) (time.Time, error) {
		_, offset, err := policyReplica.InvoiceTerms(ctx, tid)
		if err != nil {
			return time.Time{}, fmt.Errorf("read the business day: %w", err)
		}
		return expiry.BusinessDay(now(), offset), nil
	}
	applyCredit := orderscommand.NewApplyCreditHandler(tx, customerAccounts, receipts, creditApplications, creditBalances, policyReplica, now, newCreditApplicationID)
	// apply credit plan 2 T9: the money a cancel frees, advance refunds
	orderMoney := ordersadapters.NewOrderMoney(pool, tx)
	advanceRefunds := ordersadapters.NewAdvanceRefundRepository(pool, tx)
	receiptEffects := ordersadapters.NewReceiptOrderEffectRepository(pool, tx)
	newAdvanceRefundID := func() advancerefund.ID { return advancerefund.ID(ids.NewV7().String()) }
	clearCheque := orderscommand.NewClearChequeHandler(tx, customerAccounts, cheques, payments, enqueuer, policyReplica, now, newPaymentID)

	// Which orders a caller sees follows the lead's assignee and the reporting hierarchy
	// (leadscope, ADR 0075); both live in other modules, so the composition root answers them.
	leadAssignments := bridges.NewLeadAssignments(tx)
	team := NewProductionHierarchyReader(tx)

	// Price integrity: every price on a quotation line comes from Inventory's product master.
	prices := bridges.CatalogPrices{Prices: inventoryquery.NewProductPricesHandler(inventoryadapters.NewProductReader(pool, tx),
		inventoryadapters.NewPolicyReplicaRepository(pool, tx), now)}
	approvals := ordersadapters.NewApprovalRepository(pool, tx)
	schemes := ordersadapters.NewSchemeRepository(pool, tx)
	writeOffs := ordersadapters.NewWriteOffRepository(pool, tx)
	balances := ordersadapters.NewReceivableBalances(pool, tx)
	approvalReads := wireOrdersApprovalReads(deps)
	newApprovalID := func() approval.ID { return approval.ID(ids.NewV7().String()) }
	newWriteOffID := func() writeoff.ID { return writeoff.ID(ids.NewV7().String()) }

	// Sales targets: the tree's people are Identity's and the product names Inventory's, so the
	// composition root binds them; the business day (which month is past) is the company's policy.
	targetReader := ordersadapters.NewTargetReader(pool, tx)
	people, products := bridges.NewTargetPeople(tx), bridges.NewTargetProducts(tx)
	businessOffset := func(ctx context.Context, tenantID tenancy.ID) (int, error) {
		v, err := policyReplica.ReadPolicy(ctx, tenantID)
		if err != nil {
			return 0, fmt.Errorf("read policy: %w", err)
		}
		return v.Policy.Expiry.BusinessDayUTCOffsetMinutes, nil
	}

	// a quotation is taxed between the company's state (Identity: its GSTIN) and the customer lead's
	// (CRM: the state on the lead), read when each revision is made (PUR-I26)
	supplyStates := bridges.NewSupplyStates(tx)
	// an invoice is issued only on held batches with an MRP, by a company with its GSTIN and state, to a
	// customer with a state, as each is recorded when it is issued (an imported record may lack one)
	invoiceGuards := orderscommand.InvoiceOrderDeps{
		Stock: stockGuard, HeldGaps: bridges.HeldStockInvoiceGap{Held: inventoryquery.NewOrderHoldInvoiceGapHandler(heldStock)},
		Parties: supplyStates, Terms: ordersadapters.NewPolicyReplicaRepository(pool, tx), Events: enqueuer,
		Blocks: bridges.NewInvoiceParties(tx), Batches: ordersadapters.NewBatchAllocations(pool, tx),
	}
	// an order confirmed past a credit hold names its overrider (Identity's member directory, RCV-M27)
	overriders := ordersquery.WithMemberNames(bridges.NewMemberNames(tx))

	decideApproval := orderscommand.NewDecideApprovalHandler(tx, customerAccounts, approvals, team, policyReplica, orders, writeOffs, balances, documentNumbers, now, newWriteOffID)

	ordersApp := ordersapp.Application{
		LeadTeam: team,
		Leads:    leadAssignments,
		Commands: ordersapp.Commands{
			CreateQuotation:         orderscommand.NewCreateQuotationHandler(tx, quotations, documentNumbers, prices, policyReplica, supplyStates, standardTerms, now, newQuotationID).WithSchemes(schemes),
			ReviseQuotation:         orderscommand.NewReviseQuotationHandler(tx, quotations, approvals, prices, policyReplica, supplyStates, standardTerms, now).WithSchemes(schemes),
			ApproveQuotation:        orderscommand.NewApproveQuotationHandler(tx, quotations, orders, approvals, documentNumbers, policyReplica, leadAssignments, now, newOrderID),
			RejectQuotation:         orderscommand.NewRejectQuotationHandler(tx, quotations, approvals, now),
			RequestDiscountApproval: orderscommand.NewRequestDiscountApprovalHandler(tx, quotations, approvals, policyReplica, now, newApprovalID),
			PostWriteOff: orderscommand.NewPostWriteOffHandler(tx, customerAccounts, orders, writeOffs, approvals, balances, documentNumbers, policyReplica, now,
				newWriteOffID, newApprovalID),
			DecideApproval:              decideApproval,
			BulkApprove:                 orderscommand.NewBulkApproveHandler(decideApproval),
			ConfirmOrder:                orderscommand.NewConfirmOrderHandler(tx, orders, quotations, payments, receipts, orderMoney, enqueuer, customerAccounts, customerAccounts, policyReplica, now, func() string { return ids.NewV7().String() }),
			PackOrder:                   orderscommand.NewPackOrderHandler(tx, orders, enqueuer, stockGuard, now),
			InvoiceOrder:                orderscommand.NewInvoiceOrderHandler(tx, orders, invoices, allocator, invoiceGuards, now, newInvoiceID),
			AttachConsignment:           orderscommand.NewAttachConsignmentHandler(orders),
			MarkOrderDelivered:          orderscommand.NewMarkOrderDeliveredHandler(orders, now),
			CompleteOrder:               orderscommand.NewCompleteOrderHandler(orders, now),
			CancelOrder:                 orderscommand.NewCancelOrderHandler(tx, orders, customerAccounts, orderMoney, policyReplica, now),
			ResendOrderCancellation:     orderscommand.NewResendOrderCancellationHandler(orders, ordersadapters.NewCancelSettlementRepository(pool, tx), now),
			ResendStockRelease:          orderscommand.NewResendStockReleaseHandler(orders, now),
			RetryReservation:            orderscommand.NewRetryReservationHandler(orders, func() string { return ids.NewV7().String() }, now),
			ResendTokenReceipt:          orderscommand.NewResendTokenReceiptHandler(tx, customerAccounts, receipts, orderscommand.NewOpenInvoiceReceivableHandler(tx, customerAccounts, receivables, tokenMoney), now),
			ResendReceiptCancel:         orderscommand.NewResendReceiptCancelHandler(tx, customerAccounts, receipts, orders, receiptEffects, now),
			DismissReceiptEffect:        orderscommand.NewDismissReceiptEffectHandler(tx, receiptEffects, ordersadapters.NewReceiptEffectDismissalRepository(pool), now),
			RecordPayment:               orderscommand.NewRecordPaymentHandler(tx, customerAccounts, orders, payments, orderMoney, now, policyReplica, newPaymentID),
			RecordReceipt:               orderscommand.NewRecordReceiptHandler(tx, customerAccounts, orders, receipts, creditApplications, creditBalances, documentNumbers, policyReplica, now, newReceiptID, newCreditApplicationID),
			ApplyCredit:                 applyCredit,
			ApplyImportCredits:          orderscommand.NewApplyImportCreditsHandler(applyCredit, importCredits, crmDirectory, slog.Default()),
			ReverseCreditApplication:    orderscommand.NewReverseCreditApplicationHandler(tx, customerAccounts, creditApplications, creditBalances, receipts, policyReplica, now, newCreditApplicationID),
			CancelReceipt:               orderscommand.NewCancelReceiptHandler(tx, customerAccounts, orders, receipts, creditApplications, creditBalances, orderMoney, policyReplica, now, newCreditApplicationID),
			RefundAdvance:               orderscommand.NewRefundAdvanceHandler(tx, customerAccounts, receipts, advanceRefunds, documentNumbers, policyReplica, now, newAdvanceRefundID),
			ReverseAdvanceRefund:        orderscommand.NewReverseAdvanceRefundHandler(tx, customerAccounts, receipts, advanceRefunds, policyReplica, now, newAdvanceRefundID),
			FillOpeningReceivableNumber: orderscommand.NewFillOpeningReceivableNumberHandler(openingReceivables),
			MintCreditNote: orderscommand.NewMintCreditNoteHandler(tx, customerAccounts, orders, orderscommand.MintCreditNoteDeps{
				CreditNotes: creditNotes, Invoices: invoices, Allocator: allocator, Now: now, NewCreditNoteID: newCreditNoteID,
				Events: enqueuer,
			}),
			MintOpeningCreditNote: orderscommand.NewMintOpeningCreditNoteHandler(orderscommand.MintOpeningCreditNoteDeps{
				UOW: tx, Money: customerAccounts, Openings: openingReceivables, CreditNotes: creditNotes, Allocator: allocator,
				Catalog: prices, SupplyStates: supplyStates, Events: enqueuer, Now: now, NewCreditNoteID: newCreditNoteID,
				Batches: bridges.BatchProducts{Batch: inventoryquery.NewGetBatchHandler(inventoryadapters.NewBatchRepository(pool, tx),
					inventoryadapters.NewPolicyReplicaRepository(pool, tx), now)},
			}),
			SetTargets:         orderscommand.NewSetTargetsHandler(tx, ordersadapters.NewTargetPlanRepository(pool, tx), people, products, businessOffset, now),
			ChangeDueDate:      orderscommand.NewChangeDueDateHandler(tx, receivables, policyReplica, now, newRowID),
			LogReminder:        orderscommand.NewLogReminderHandler(tx, receivables, now, newRowID),
			SetCustomerAccount: orderscommand.NewSetCustomerAccountHandler(tx, customerAccounts, now),

			RecordCheque:         orderscommand.NewRecordChequeHandler(tx, customerAccounts, cheques, orders, policyReplica, now, newChequeID),
			RecordChequeSeries:   orderscommand.NewRecordChequeSeriesHandler(tx, customerAccounts, cheques, orders, policyReplica, now, newChequeID),
			SetChequeAllocations: orderscommand.NewSetChequeAllocationsHandler(tx, customerAccounts, cheques, payments, orders, enqueuer, policyReplica, now, newPaymentID),
			DepositCheque:        orderscommand.NewDepositChequeHandler(tx, customerAccounts, cheques, depositSlips, policyReplica, now),
			ClearCheque:          clearCheque,
			BounceCheque:         orderscommand.NewBounceChequeHandler(tx, customerAccounts, cheques, payments, orders, enqueuer, policyReplica, now, newPaymentID),
			RepresentCheque:      orderscommand.NewRepresentChequeHandler(tx, customerAccounts, cheques, orders, policyReplica, now),
			ReturnCheque:         orderscommand.NewReturnChequeHandler(tx, customerAccounts, cheques, depositSlips, policyReplica, now),
			ChequeNotice:         orderscommand.NewChequeNoticeHandler(tx, customerAccounts, cheques, policyReplica, now),
			FileChequeComplaint:  orderscommand.NewFileChequeComplaintHandler(tx, customerAccounts, cheques, policyReplica, now),
			SettleCheque:         orderscommand.NewSettleChequeHandler(tx, customerAccounts, cheques, policyReplica, now),

			CreateDepositSlip:     orderscommand.NewCreateDepositSlipHandler(tx, customerAccounts, depositSlips, cheques, bridges.BankAccount{Get: bankAccountQuery}, documentNumbers, now, func() depositslip.ID { return depositslip.ID(ids.NewV7().String()) }),
			SetDepositSlipCheques: orderscommand.NewSetDepositSlipChequesHandler(tx, customerAccounts, depositSlips, cheques, now),
			DepositSlip:           orderscommand.NewDepositSlipHandler(tx, customerAccounts, depositSlips, cheques, policyReplica, now),
			ClearDepositSlip:      orderscommand.NewClearDepositSlipHandler(tx, depositSlips, clearCheque),

			CreateScheme:    orderscommand.NewCreateSchemeHandler(schemes, prices, now, func() scheme.ID { return scheme.ID(ids.NewV7().String()) }),
			UpdateScheme:    orderscommand.NewUpdateSchemeHandler(schemes, now),
			SetSchemeActive: orderscommand.NewSetSchemeActiveHandler(schemes, now),
		},
		Queries: ordersapp.Queries{
			ListSchemes:            ordersquery.NewListSchemesHandler(schemes, leadAssignments, policyReplica, now),
			GetScheme:              ordersquery.NewGetSchemeHandler(schemes, leadAssignments, crmDirectory, policyReplica, now),
			UnknownSchemeCustomers: ordersquery.NewUnknownSchemeCustomersHandler(leadAssignments, crmDirectory),
			ApplicableSchemes:      ordersquery.NewApplicableSchemesHandler(schemes, leadAssignments, policyReplica, now),
			GetOrder: ordersquery.NewGetOrderHandler(orders, leadAssignments, customers, overriders, ordersquery.WithClock(now),
				ordersquery.WithGateFacts(ordersadapters.NewGateFacts(pool, tx))),
			ListOrdersPage:           ordersquery.NewListOrdersPageHandler(ordersadapters.NewOrderReader(pool, tx), leadAssignments, customers, businessDay, overriders, ordersquery.WithClock(now), ordersquery.WithTeam(team), ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), slog.Default())),
			ListQuotationsPage:       ordersquery.NewListQuotationsPageHandler(ordersadapters.NewQuotationReader(pool, tx), leadAssignments, customers, businessDay, ordersquery.WithTeam(team), ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), slog.Default())),
			GetQuotation:             ordersquery.NewGetQuotationHandler(quotations, leadAssignments, customers),
			GetInvoiceByOrder:        ordersquery.NewGetInvoiceByOrderHandler(orders, invoices, creditNotes, leadAssignments),
			GetInvoice:               ordersquery.NewGetInvoiceHandler(orders, invoices, creditNotes, leadAssignments),
			ListInvoices:             ordersquery.NewListInvoicesPageHandler(ordersadapters.NewInvoiceListReader(pool, tx), leadAssignments, customers, businessDay, ordersquery.WithClock(now), ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), slog.Default())),
			ListPaymentsByOrder:      ordersquery.NewListPaymentsByOrderHandler(orders, payments, leadAssignments),
			ListCreditNotesByOrder:   ordersquery.NewListCreditNotesByOrderHandler(orders, invoices, creditNotes, leadAssignments),
			GetCreditNote:            ordersquery.NewGetCreditNoteHandler(orders, invoices, creditNotes, leadAssignments),
			GetPolicy:                ordersquery.NewGetPolicyHandler(ordersadapters.NewPolicyReplicaRepository(pool, tx)),
			ListApprovals:            ordersquery.NewListApprovalsHandler(approvalReads),
			GetApproval:              ordersquery.NewGetApprovalHandler(approvalReads),
			OldestDecidableApprovals: ordersquery.NewOldestDecidableApprovalsHandler(approvalReads),
			QuotationDiscount:        ordersquery.NewQuotationDiscountHandler(approvalReads),
			PricingRules:             ordersquery.NewPricingRulesHandler(approvalReads),
			OrderReceivable:          ordersquery.NewOrderReceivableHandler(balances),
			OrderToken:               ordersquery.NewOrderTokenHandler(receipts, payments, cheques, creditApplications, now),
			OrderCancellation:        ordersquery.NewOrderCancellationHandler(ordersadapters.NewCancelSettlementRepository(pool, tx), orderMoney, now),
			OrderHeldMoney:           ordersquery.NewOrderHeldMoneyHandler(orderMoney),
			ListReceipts:             ordersquery.NewListReceiptsPageHandler(ordersadapters.NewReceiptReader(pool, tx), leadAssignments, customers, ordersquery.WithClock(now), ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), slog.Default())),
			GetReceipt:               ordersquery.NewGetReceiptHandler(receipts, advanceRefunds, receiptEffects, orders, leadAssignments, ordersquery.NewReceiptCancelOfferHandler(creditApplications, creditBalances, orderMoney), customers),
			OrderReceiptEffects:      ordersquery.NewOrderReceiptEffectsHandler(receiptEffects),
			CreditRecordScope:        ordersquery.NewCreditRecordScopeHandler(creditApplications, advanceRefunds, leadAssignments),
			CreditDocumentsScope:     ordersquery.NewCreditDocumentsScopeHandler(receipts, creditBalances, leadAssignments),
			ListCreditApplications:   ordersquery.NewListCreditApplicationsHandler(creditReader, receipts, creditBalances, leadAssignments),
			GetCustomerCredits:       ordersquery.NewGetCustomerCreditsHandler(creditReader, leadAssignments, businessDay),
			GetCustomerStatement:     ordersquery.NewGetCustomerStatementHandler(creditReader, leadAssignments, businessDay, customers),
			ImportCreditPreview:      ordersquery.NewImportCreditPreviewHandler(importCredits, importBusinessDay, customers),
			ListWriteOffsByOrder:     ordersquery.NewListWriteOffsByOrderHandler(orders, writeOffs, leadAssignments),
			GetTargets:               ordersquery.NewGetTargetsHandler(targetReader, people, products, policyReplica, now),
			GetTargetHistory:         ordersquery.NewGetTargetHistoryHandler(targetReader, people, products),
			ListReceivables:          ordersquery.NewListReceivablesPageHandler(receivables, leadAssignments, customers, businessDay, ordersquery.WithTeam(team), ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), slog.Default())),
			GetReceivable:            ordersquery.NewGetReceivableHandler(receivables, leadAssignments, customers, businessDay),
			GetOpeningReceivable:     ordersquery.NewGetOpeningReceivableHandler(openingReceivables, receivables, creditNotes, leadAssignments, customers, businessDay),
			ListCheques:              ordersquery.NewListChequesPageHandler(cheques, leadAssignments, customers, businessDay, ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), slog.Default())),
			GetCheque:                ordersquery.NewGetChequeHandler(cheques, cheques, leadAssignments, customers, businessDay),
			ListDepositSlips:         ordersquery.NewListDepositSlipsPageHandler(depositSlips, policyReplica),
			GetDepositSlip:           ordersquery.NewGetDepositSlipHandler(depositSlips, depositSlips),
			GetCustomerAccount:       ordersquery.NewGetCustomerAccountHandler(customerAccounts, customerAccounts, leadAssignments, customers, businessDay),
			ListCustomerAccounts:     ordersquery.NewListCustomerAccountsHandler(customerAccounts, leadAssignments, customers, businessDay, ordersquery.WithTeam(team)),
		},
	}
	return withOrdersImports(ordersApp, deps)
}
