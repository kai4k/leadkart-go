// Package service is the composition root of the Orders module (TDL): it builds Orders' repositories and
// handlers, and takes what Orders asks of other modules as interfaces Orders owns. The host passes the real
// bridges; a component test passes fakes. No business logic.
package service

import (
	"context"
	"fmt"
	"github.com/google/uuid"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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
	"github.com/leadkart/leadkart-go/internal/orders/domain/pricelist"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/scheme"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// Platform is what every module is handed: the pool, the transactor, the logger and the clock (nil: time.Now).
type Platform struct {
	Pool *pg.Pool
	Tx   *pg.Transactor
	Now  func() time.Time
	Log  *slog.Logger
}

func (p Platform) clock() func() time.Time {
	if p.Now == nil {
		return time.Now
	}
	return p.Now
}

// Team answers who reports to a member (Identity).
type Team interface {
	ordersquery.TeamReader
	orderscommand.TeamReader
}

// Leads answers which member a lead is assigned to (CRM).
type Leads interface {
	ordersquery.LeadSource
	orderscommand.SellerResolver
}

// Customers answers a lead's name and phone (CRM).
type Customers interface {
	ordersquery.LeadDirectory
	orderscommand.CustomerNamer
}

// Neighbours is everything Orders asks of other modules.
type Neighbours struct {
	Team         Team                            // Identity: the reporting tree
	MemberNames  ordersquery.MemberNameReader    // Identity: the member directory
	TargetPeople targetplan.MemberLister         // Identity: who can carry a sales target
	Leads        Leads                           // CRM: who a lead is assigned to
	Customers    Customers                       // CRM: a lead's contact
	CustomerKeys orderscommand.CustomerKeyReader // CRM: the customers an import row may name

	Stock          orderscommand.StockExpiryChecker        // Inventory: the held batches' expiry
	HeldGaps       orderscommand.HeldStockInvoiceGapReader // Inventory: what the held batches lack to be invoiced
	Prices         orderscommand.CatalogReader             // Inventory: the product master's prices
	SKUs           orderscommand.SKUReader                 // Inventory: products by SKU
	BatchProducts  orderscommand.BatchProductReader        // Inventory: a batch's product
	TargetProducts targetplan.Products                     // Inventory: product names

	SupplyStates   orderscommand.SupplyStatesReader   // Identity and CRM: the parties' GST states
	InvoiceParties orderscommand.InvoicePartiesReader // Identity and CRM: the blocks an invoice freezes
	BankAccounts   orderscommand.BankAccountReader    // Company settings
	HeldRows       orderscommand.HeldRowReader        // the Import inbox
	CompanyGSTIN   ordersquery.CompanyGSTINReader     // Identity: the GSTIN the returns are filed under
}

// NewApprovalReads is the discount and write-off request reads: the Orders routes and the Home's approvals
// window share them, so the queue the Home counts is the queue the box lists.
func NewApprovalReads(p Platform, n Neighbours) ordersquery.ApprovalReads {
	return ordersquery.NewApprovalReads(ordersadapters.NewApprovalRepository(p.Pool, p.Tx), n.Team,
		ordersadapters.NewPolicyReplicaRepository(p.Pool, p.Tx), n.MemberNames, ordersquery.WithCustomers(n.Customers))
}

// NewTargetsBoard is the targets board read: the Orders routes and the Analytics scorecards share it.
func NewTargetsBoard(p Platform, n Neighbours) ordersquery.GetTargetsHandler {
	return ordersquery.NewGetTargetsHandler(ordersadapters.NewTargetReader(p.Pool, p.Tx), n.TargetPeople, n.TargetProducts,
		ordersadapters.NewPolicyReplicaRepository(p.Pool, p.Tx), p.clock())
}

// NewLists builds the lists and reports that have an export file, with their scope. The API serves them and
// the worker writes the files, so both take them from here; only what an export calls is set.
func NewLists(p Platform, n Neighbours) ordersapp.Application {
	pool, tx, now := p.Pool, p.Tx, p.clock()
	customers := ordersquery.WithCustomers(n.Customers)
	businessDay := ordersquery.WithPolicy(ordersadapters.NewPolicyReplicaRepository(pool, tx)) // placed_from / placed_to in the company's day
	measure := ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), p.Log)
	return ordersapp.Application{
		LeadTeam: n.Team,
		Leads:    n.Leads,
		Queries: ordersapp.Queries{
			ListOrdersPage: ordersquery.NewListOrdersPageHandler(ordersadapters.NewOrderReader(pool, tx), n.Leads, customers, businessDay,
				ordersquery.WithMemberNames(n.MemberNames), ordersquery.WithClock(now), ordersquery.WithTeam(n.Team), measure),
			ListReceivables: ordersquery.NewListReceivablesPageHandler(ordersadapters.NewReceivableStore(pool, tx), n.Leads, customers, businessDay,
				ordersquery.WithTeam(n.Team), measure),
			ListCustomerAccounts: ordersquery.NewListCustomerAccountsHandler(ordersadapters.NewCustomerAccountRepository(pool, tx), n.Leads, customers, businessDay,
				ordersquery.WithTeam(n.Team)),
			ListInvoices: ordersquery.NewListInvoicesPageHandler(ordersadapters.NewInvoiceListReader(pool, tx), n.Leads, customers, businessDay,
				ordersquery.WithClock(now), measure),
			SalesRegister: ordersquery.NewSalesRegisterHandler(ordersadapters.NewReportReader(pool, tx), n.Leads, n.MemberNames),
			Gstr1:         ordersquery.NewGstr1Handler(ordersadapters.NewReportReader(pool, tx), n.CompanyGSTIN),
			StandardReports: ordersquery.NewStandardReports(ordersadapters.NewReportReader(pool, tx), n.Leads, n.MemberNames,
				n.Customers),
			ListQuotationsPage: ordersquery.NewListQuotationsPageHandler(ordersadapters.NewQuotationReader(pool, tx), n.Leads, customers, businessDay, ordersquery.WithTeam(n.Team), measure),
			ListCheques:        ordersquery.NewListChequesPageHandler(ordersadapters.NewChequeRepository(pool, tx), n.Leads, customers, businessDay, measure),
			ListDepositSlips:   ordersquery.NewListDepositSlipsPageHandler(ordersadapters.NewDepositSlipRepository(pool, tx), ordersadapters.NewPolicyReplicaRepository(pool, tx)),
			ListReceipts:       ordersquery.NewListReceiptsPageHandler(ordersadapters.NewReceiptReader(pool, tx), n.Leads, customers, ordersquery.WithClock(now), measure),
			GetPolicy:          ordersquery.NewGetPolicyHandler(ordersadapters.NewPolicyReplicaRepository(pool, tx)),
		},
	}
}

// NewApplication builds Orders, its workbook kinds (customer_accounts and opening_receivables, ADR 0081)
// included. The saga subscribers are [NewSubscribers].
func NewApplication(p Platform, n Neighbours) ordersapp.Application {
	pool, tx, now := p.Pool, p.Tx, p.clock()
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
	customers := ordersquery.WithCustomers(n.Customers)
	businessDay := ordersquery.WithPolicy(ordersadapters.NewPolicyReplicaRepository(pool, tx)) // placed_from / placed_to in the company's day
	enqueuer := ordersadapters.NewOutboxEnqueuer()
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
	customerStanding := ordersadapters.NewCustomerStandingRepository(pool, tx)
	licenceWarning := ordersquery.WithLicenceWarning(customerStanding, policyReplica, n.Prices, now)
	customerAccounts := ordersadapters.NewCustomerAccountRepository(pool, tx)
	depositSlips := ordersadapters.NewDepositSlipRepository(pool, tx)
	standardTerms := orderscommand.NewStandardTerms(customerAccounts, policyReplica)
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

	lists := NewLists(p, n)

	approvals := ordersadapters.NewApprovalRepository(pool, tx)
	schemes := ordersadapters.NewSchemeRepository(pool, tx)
	priceLists := ordersadapters.NewPriceListRepository(pool, tx)
	writeOffs := ordersadapters.NewWriteOffRepository(pool, tx)
	balances := ordersadapters.NewReceivableBalances(pool, tx)
	approvalReads := NewApprovalReads(p, n)
	newApprovalID := func() approval.ID { return approval.ID(ids.NewV7().String()) }
	newWriteOffID := func() writeoff.ID { return writeoff.ID(ids.NewV7().String()) }

	targetReader := ordersadapters.NewTargetReader(pool, tx)
	businessOffset := func(ctx context.Context, tenantID tenancy.ID) (int, error) {
		v, err := policyReplica.ReadPolicy(ctx, tenantID)
		if err != nil {
			return 0, fmt.Errorf("read policy: %w", err)
		}
		return v.Policy.Expiry.BusinessDayUTCOffsetMinutes, nil
	}

	// an invoice is issued only on held batches with an MRP, by a company with its GSTIN and state, to a
	// customer with a state, as each is recorded when it is issued (an imported record may lack one)
	invoiceGuards := orderscommand.InvoiceOrderDeps{
		Stock: n.Stock, HeldGaps: n.HeldGaps,
		Parties: n.SupplyStates, Terms: ordersadapters.NewPolicyReplicaRepository(pool, tx), Events: enqueuer,
		Blocks: n.InvoiceParties, Batches: ordersadapters.NewBatchAllocations(pool, tx),
	}
	// an order confirmed past a credit hold names its overrider (Identity's member directory, RCV-M27)
	overriders := ordersquery.WithMemberNames(n.MemberNames)

	decideApproval := orderscommand.NewDecideApprovalHandler(tx, customerAccounts, approvals, n.Team, policyReplica, orders, writeOffs, balances, documentNumbers, now, newWriteOffID)

	ordersApp := ordersapp.Application{
		LeadTeam: n.Team,
		Leads:    n.Leads,
		Commands: ordersapp.Commands{
			CreateQuotation:         orderscommand.NewCreateQuotationHandler(tx, quotations, documentNumbers, n.Prices, policyReplica, n.SupplyStates, standardTerms, now, newQuotationID).WithSchemes(schemes).WithStanding(customerStanding).WithPriceLists(priceLists),
			ReviseQuotation:         orderscommand.NewReviseQuotationHandler(tx, quotations, approvals, n.Prices, policyReplica, n.SupplyStates, standardTerms, now).WithSchemes(schemes).WithPriceLists(priceLists),
			ApproveQuotation:        orderscommand.NewApproveQuotationHandler(tx, quotations, orders, approvals, documentNumbers, policyReplica, n.Leads, now, newOrderID),
			RejectQuotation:         orderscommand.NewRejectQuotationHandler(tx, quotations, approvals, now),
			RequestDiscountApproval: orderscommand.NewRequestDiscountApprovalHandler(tx, quotations, approvals, policyReplica, now, newApprovalID),
			PostWriteOff: orderscommand.NewPostWriteOffHandler(tx, customerAccounts, orders, writeOffs, approvals, balances, documentNumbers, policyReplica, now,
				newWriteOffID, newApprovalID),
			ReverseCreditNote: orderscommand.NewReverseCreditNoteHandler(orderscommand.ReverseCreditNoteDeps{NewRequestID: uuid.NewString,
				UOW: tx, Money: customerAccounts, Restocks: creditNotes, Openings: openingReceivables, Orders: orders,
				Notes: orderscommand.MintCreditNoteDeps{Events: enqueuer, CreditNotes: creditNotes, Invoices: invoices,
					Allocator: allocator, Now: now, NewCreditNoteID: newCreditNoteID},
			}),
			ReverseWriteOff:           orderscommand.NewReverseWriteOffHandler(tx, customerAccounts, orders, writeOffs, documentNumbers, now, newWriteOffID),
			DecideApproval:            decideApproval,
			BulkApprove:               orderscommand.NewBulkApproveHandler(decideApproval),
			ConfirmOrder:              orderscommand.NewConfirmOrderHandler(tx, orders, quotations, payments, receipts, orderMoney, enqueuer, customerAccounts, customerAccounts, policyReplica, now, func() string { return ids.NewV7().String() }).WithLicenceGate(customerStanding, policyReplica, n.Prices),
			PackOrder:                 orderscommand.NewPackOrderHandler(tx, orders, enqueuer, n.Stock, now),
			InvoiceOrder:              orderscommand.NewInvoiceOrderHandler(tx, orders, invoices, allocator, invoiceGuards, now, newInvoiceID),
			AttachConsignment:         orderscommand.NewAttachConsignmentHandler(orders),
			MarkOrderDelivered:        orderscommand.NewMarkOrderDeliveredHandler(orders),
			CompleteOrder:             orderscommand.NewCompleteOrderHandler(orders, now),
			CancelOrder:               orderscommand.NewCancelOrderHandler(tx, orders, customerAccounts, orderMoney, policyReplica, now),
			ResendOrderCancellation:   orderscommand.NewResendOrderCancellationHandler(orders, ordersadapters.NewCancelSettlementRepository(pool, tx), now),
			ResendStockRelease:        orderscommand.NewResendStockReleaseHandler(orders, now),
			ResendRestock:             orderscommand.NewResendRestockHandler(tx, creditNotes, creditNotes, invoices, enqueuer, now),
			ResendCreditNoteReversal:  orderscommand.NewResendCreditNoteReversalHandler(tx, creditNotes, creditNotes, enqueuer, now),
			AbandonCreditNoteReversal: orderscommand.NewAbandonCreditNoteReversalHandler(tx, creditNotes, creditNotes, enqueuer, now),
			RetryReservation:          orderscommand.NewRetryReservationHandler(orders, func() string { return ids.NewV7().String() }, n.Stock, now),
			AmendOrder: orderscommand.NewAmendOrderHandler(tx, orders, n.Prices, policyReplica, priceLists, schemes,
				func() string { return ids.NewV7().String() }, now),
			ApplyShortageChoice: orderscommand.NewApplyShortageChoiceHandler(tx, orders, documentNumbers, policyReplica, newOrderID,
				func() string { return ids.NewV7().String() }, now),
			ResendTokenReceipt:          orderscommand.NewResendTokenReceiptHandler(tx, customerAccounts, receipts, orderscommand.NewOpenInvoiceReceivableHandler(tx, customerAccounts, receivables, tokenMoney), now),
			ResendReceiptCancel:         orderscommand.NewResendReceiptCancelHandler(tx, customerAccounts, receipts, orders, receiptEffects, now),
			DismissReceiptEffect:        orderscommand.NewDismissReceiptEffectHandler(tx, receiptEffects, ordersadapters.NewReceiptEffectDismissalRepository(pool), now),
			RecordPayment:               orderscommand.NewRecordPaymentHandler(tx, customerAccounts, orders, payments, orderMoney, now, policyReplica, newPaymentID),
			ReverseRefund:               orderscommand.NewReverseRefundHandler(tx, customerAccounts, orders, payments, now, newPaymentID),
			RecordReceipt:               orderscommand.NewRecordReceiptHandler(tx, customerAccounts, orders, receipts, creditApplications, creditBalances, documentNumbers, n.InvoiceParties, policyReplica, now, newReceiptID, newCreditApplicationID),
			ApplyCredit:                 applyCredit,
			ApplyImportCredits:          orderscommand.NewApplyImportCreditsHandler(applyCredit, importCredits, n.Customers, p.Log),
			ReverseCreditApplication:    orderscommand.NewReverseCreditApplicationHandler(tx, customerAccounts, creditApplications, creditBalances, receipts, policyReplica, now, newCreditApplicationID),
			CancelReceipt:               orderscommand.NewCancelReceiptHandler(tx, customerAccounts, orders, receipts, creditApplications, creditBalances, orderMoney, policyReplica, now, newCreditApplicationID),
			RefundAdvance:               orderscommand.NewRefundAdvanceHandler(tx, customerAccounts, receipts, advanceRefunds, documentNumbers, policyReplica, now, newAdvanceRefundID),
			ReverseAdvanceRefund:        orderscommand.NewReverseAdvanceRefundHandler(tx, customerAccounts, receipts, advanceRefunds, policyReplica, now, newAdvanceRefundID),
			FillOpeningReceivableNumber: orderscommand.NewFillOpeningReceivableNumberHandler(openingReceivables),
			MintCreditNote: orderscommand.NewMintCreditNoteHandler(tx, customerAccounts, orders, orderscommand.MintCreditNoteDeps{
				CreditNotes: creditNotes, Invoices: invoices, Allocator: allocator, Now: now, NewCreditNoteID: newCreditNoteID,
				Events: enqueuer,
			}),
			CancelOpeningReceivable: orderscommand.NewCancelOpeningReceivableHandler(tx, customerAccounts, openingReceivables, now),
			MintOpeningCreditNote: orderscommand.NewMintOpeningCreditNoteHandler(orderscommand.MintOpeningCreditNoteDeps{
				UOW: tx, Money: customerAccounts, Openings: openingReceivables, CreditNotes: creditNotes, Allocator: allocator,
				Catalog: n.Prices, SupplyStates: n.SupplyStates, Parties: n.InvoiceParties, Terms: policyReplica, Events: enqueuer, Now: now, NewCreditNoteID: newCreditNoteID,
				Batches: n.BatchProducts,
			}),
			SetTargets:         orderscommand.NewSetTargetsHandler(tx, ordersadapters.NewTargetPlanRepository(pool, tx), n.TargetPeople, n.TargetProducts, businessOffset, now),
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
			UndoChequeDeposit:    orderscommand.NewUndoChequeDepositHandler(tx, customerAccounts, cheques, now),
			UndoChequeClearance:  orderscommand.NewUndoChequeClearanceHandler(tx, customerAccounts, cheques, payments, enqueuer, now, newPaymentID),
			UndoChequeSettlement: orderscommand.NewUndoChequeSettlementHandler(tx, customerAccounts, cheques, now),

			CreateDepositSlip:     orderscommand.NewCreateDepositSlipHandler(tx, customerAccounts, depositSlips, cheques, n.BankAccounts, documentNumbers, now, func() depositslip.ID { return depositslip.ID(ids.NewV7().String()) }),
			SetDepositSlipCheques: orderscommand.NewSetDepositSlipChequesHandler(tx, customerAccounts, depositSlips, cheques, now),
			DepositSlip:           orderscommand.NewDepositSlipHandler(tx, customerAccounts, depositSlips, cheques, n.InvoiceParties, n.BankAccounts, policyReplica, now),
			ClearDepositSlip:      orderscommand.NewClearDepositSlipHandler(tx, depositSlips, clearCheque),

			CreateScheme:    orderscommand.NewCreateSchemeHandler(schemes, n.Prices, now, func() scheme.ID { return scheme.ID(ids.NewV7().String()) }),
			UpdateScheme:    orderscommand.NewUpdateSchemeHandler(schemes, now),
			SetSchemeActive: orderscommand.NewSetSchemeActiveHandler(schemes, now),

			CreatePriceList:    orderscommand.NewCreatePriceListHandler(priceLists, now, func() pricelist.ID { return pricelist.ID(ids.NewV7().String()) }),
			UpdatePriceList:    orderscommand.NewUpdatePriceListHandler(priceLists, policyReplica, now),
			SetPriceListItems:  orderscommand.NewSetPriceListItemsHandler(priceLists, n.Prices, n.SKUs, policyReplica, now),
			SetPriceListActive: orderscommand.NewSetPriceListActiveHandler(priceLists, policyReplica, now),
		},
		Queries: ordersapp.Queries{
			ListSchemes:            ordersquery.NewListSchemesHandler(schemes, n.Leads, policyReplica, now),
			GetScheme:              ordersquery.NewGetSchemeHandler(schemes, n.Leads, n.Customers, policyReplica, now),
			UnknownSchemeCustomers: ordersquery.NewUnknownSchemeCustomersHandler(n.Leads, n.Customers),
			ApplicableSchemes:      ordersquery.NewApplicableSchemesHandler(schemes, n.Leads, policyReplica, now),
			ApplicableRates:        ordersquery.NewApplicableRatesHandler(priceLists, n.Leads, policyReplica, now),
			ListPriceLists:         ordersquery.NewListPriceListsHandler(priceLists, n.Leads, n.Customers, policyReplica, now),
			GetPriceList:           ordersquery.NewGetPriceListHandler(priceLists, n.Leads, n.Customers, policyReplica, now),
			GetOrder: ordersquery.NewGetOrderHandler(orders, n.Leads, customers, overriders, ordersquery.WithClock(now), ordersquery.WithPolicy(policyReplica), ordersquery.WithBackorders(orders),
				ordersquery.WithGateFacts(ordersadapters.NewGateFacts(pool, tx))),
			ListOrdersPage:           lists.Queries.ListOrdersPage,
			SalesRegister:            lists.Queries.SalesRegister,
			Gstr1:                    lists.Queries.Gstr1,
			StandardReports:          lists.Queries.StandardReports,
			ListQuotationsPage:       lists.Queries.ListQuotationsPage,
			GetQuotation:             ordersquery.NewGetQuotationHandler(quotations, n.Leads, customers, licenceWarning),
			GetInvoiceByOrder:        ordersquery.NewGetInvoiceByOrderHandler(orders, invoices, creditNotes, n.Leads, ordersquery.WithClock(now)),
			GetInvoice:               ordersquery.NewGetInvoiceHandler(orders, invoices, creditNotes, n.Leads, ordersquery.WithClock(now)),
			ListInvoices:             ordersquery.NewListInvoicesPageHandler(ordersadapters.NewInvoiceListReader(pool, tx), n.Leads, customers, businessDay, ordersquery.WithClock(now), ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), p.Log)),
			ListPaymentsByOrder:      ordersquery.NewListPaymentsByOrderHandler(orders, payments, n.Leads),
			ListCreditNotesByOrder:   ordersquery.NewListCreditNotesByOrderHandler(orders, invoices, creditNotes, n.Leads, ordersquery.WithClock(now)),
			GetCreditNote:            ordersquery.NewGetCreditNoteHandler(orders, invoices, creditNotes, openingReceivables, n.Leads, ordersquery.WithClock(now)),
			GetPolicy:                lists.Queries.GetPolicy,
			ListApprovals:            ordersquery.NewListApprovalsHandler(approvalReads),
			GetApproval:              ordersquery.NewGetApprovalHandler(approvalReads),
			OldestDecidableApprovals: ordersquery.NewOldestDecidableApprovalsHandler(approvalReads),
			QuotationDiscount:        ordersquery.NewQuotationDiscountHandler(approvalReads),
			PricingRules:             ordersquery.NewPricingRulesHandler(approvalReads),
			OrderReceivable:          ordersquery.NewOrderReceivableHandler(balances),
			OrderToken:               ordersquery.NewOrderTokenHandler(receipts, payments, cheques, creditApplications, now),
			OrderCancellation:        ordersquery.NewOrderCancellationHandler(ordersadapters.NewCancelSettlementRepository(pool, tx), orderMoney, now),
			OrderHeldMoney:           ordersquery.NewOrderHeldMoneyHandler(orderMoney),
			ListReceipts:             lists.Queries.ListReceipts,
			GetReceipt:               ordersquery.NewGetReceiptHandler(receipts, advanceRefunds, receiptEffects, orders, n.Leads, ordersquery.NewReceiptCancelOfferHandler(creditApplications, creditBalances, orderMoney), customers),
			OrderReceiptEffects:      ordersquery.NewOrderReceiptEffectsHandler(receiptEffects),
			CreditRecordScope:        ordersquery.NewCreditRecordScopeHandler(creditApplications, advanceRefunds, n.Leads),
			CreditDocumentsScope:     ordersquery.NewCreditDocumentsScopeHandler(receipts, creditBalances, n.Leads),
			ListCreditApplications:   ordersquery.NewListCreditApplicationsHandler(creditReader, receipts, creditBalances, n.Leads),
			GetCustomerCredits:       ordersquery.NewGetCustomerCreditsHandler(creditReader, n.Leads, businessDay),
			GetCustomerStatement:     ordersquery.NewGetCustomerStatementHandler(creditReader, n.Leads, businessDay, customers),
			ImportCreditPreview:      ordersquery.NewImportCreditPreviewHandler(importCredits, importBusinessDay, customers),
			ListWriteOffsByOrder:     ordersquery.NewListWriteOffsByOrderHandler(orders, writeOffs, n.Leads),
			GetTargets:               NewTargetsBoard(p, n),
			GetTargetHistory:         ordersquery.NewGetTargetHistoryHandler(targetReader, n.TargetPeople, n.TargetProducts),
			ListReceivables:          lists.Queries.ListReceivables,
			GetReceivable:            ordersquery.NewGetReceivableHandler(receivables, n.Leads, customers, businessDay),
			GetOpeningReceivable:     ordersquery.NewGetOpeningReceivableHandler(openingReceivables, receivables, creditNotes, n.Leads, customers, businessDay),
			ListCheques:              lists.Queries.ListCheques,
			GetCheque:                ordersquery.NewGetChequeHandler(cheques, cheques, n.Leads, customers, businessDay),
			ListDepositSlips:         lists.Queries.ListDepositSlips,
			GetDepositSlip:           ordersquery.NewGetDepositSlipHandler(depositSlips, depositSlips),
			GetCustomerAccount:       ordersquery.NewGetCustomerAccountHandler(customerAccounts, customerAccounts, n.Leads, customers, businessDay),
			ListCustomerAccounts:     lists.Queries.ListCustomerAccounts,
		},
	}
	customerAccountsImport := orderscommand.NewImportCustomerAccountsHandler(tx, n.CustomerKeys, customerAccounts, n.HeldRows,
		enqueuer, now, ids.NewV7)
	openingReceivablesImport := orderscommand.NewImportOpeningReceivablesHandler(tx, openingReceivables, customerAccounts,
		policyReplica, n.HeldRows, enqueuer, now, newRowID, ids.NewV7)
	ordersApp.Commands.ImportCustomerAccounts = &customerAccountsImport
	ordersApp.Commands.ImportOpeningReceivables = &openingReceivablesImport
	return ordersApp
}
