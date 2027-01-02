package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"slices"
)

// ListSpecs are the orders module's lists in the one list-key namespace (ADR 0089, list sort and
// filter): each list's key, route, offered sorts, view sorts, filters and saved-view page keys, plus
// any report it serves ("reports.<kebab-key>"). internal/host/listregistry assembles every module's;
// TestListSpecs_MatchOpenAPISortEnums holds each routed one to its OpenAPI operation. Each spec is
// one unexported package var here, answered as the same pointer on every call: the registry seals it
// at startup and the list's handlers parse through it (listquery.Seal). Its other lists join as they
// adopt the shared grammar.
func ListSpecs() []*listquery.ListSpec {
	return []*listquery.ListSpec{receiptsSpec, quotationsSpec, ordersSpec, chequesSpec, depositSlipsSpec, approvalsSpec, receivablesSpec, customersSpec, invoicesSpec, salesRegisterSpec, gstr1Spec, gstr3bSpec,
		salesLinesSpec, salesBatchesSpec, scheduledDrugSalesSpec, collectionsSpec, ageingSpec, approvalsReportSpec, chequeBouncesSpec}
}

// savedPaise is an amount a saved view may store: below every 10-digit mobile number (they start at 6),
// so no phone number fits.
var savedPaise = listquery.Number(0, 5_999_999_999)

// receivableSorts are the Due list's sorts; the first is the default.
var receivableSorts = []listquery.SortOption{
	{Sort: listquery.Sort{Key: query.ReceivableSortDue, Dir: listquery.Asc}, Kind: pagination.ValueTime},
	{Sort: listquery.Sort{Key: query.ReceivableSortOutstanding, Dir: listquery.Desc}, Kind: pagination.ValueNum},
	{Sort: listquery.Sort{Key: query.ReceivableSortOutstanding, Dir: listquery.Asc}, Kind: pagination.ValueNum},
	{Sort: listquery.Sort{Key: query.ReceivableSortIssued, Dir: listquery.Desc}, Kind: pagination.ValueTime},
}

// receivablesSpec is GET /orders/receivables, the Due list (ADR 0089): filtered by due status and ageing bucket, the
// opening bills without a number, owner or team, issue date, outstanding, a cheque in hand, one customer, the
// customer's name and the invoice number.
var receivablesSpec = &listquery.ListSpec{
	Key:   pagination.ListOrdersReceivables,
	Route: "GET /api/v1/orders/receivables",
	Sorts: receivableSorts,
	Filters: []string{
		"status", "bucket", "missing", "owner", "team", "issued_from", "issued_to", "outstanding_min", "outstanding_max",
		"cheque_in_hand", "customer", "number", "customer_lead_id",
	},
	PageKeys: []string{"owner", "team"},
	URLValues: map[string]listquery.Param{
		"status":          listquery.Enum("not_due", "due_soon", "due_today", "overdue"),
		"bucket":          listquery.Enum("not_due", "1-30", "31-60", "61-90", "90+"),
		"missing":         listquery.Enum("bill_number"),
		"issued_from":     listquery.Date(),
		"issued_to":       listquery.Date(),
		"outstanding_min": savedPaise,
		"outstanding_max": savedPaise,
		"cheque_in_hand":  listquery.Bool(),
	},
}

// receiptsSpec is GET /orders/receipts (AC3b part 3): the receipt's date (received_on, its default, newest first) and its
// amount, each both ways. The customer's name is no sort: it lives in CRM, so no index of Orders can serve it. Filters:
// status, method, a received_on range, one customer or one order (record ids), and q, a prefix search over the receipt's
// number (RCT-0042) and reference and over the customers whose name starts with it. No member filter: the caller's lead
// scope narrows the list as before (ADR 0075), so there are no page keys.
var receiptsSpec = &listquery.ListSpec{
	Key:   pagination.ListOrdersReceipts,
	Route: "GET /api/v1/orders/receipts",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "date", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "date", Dir: listquery.Asc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "amount", Dir: listquery.Desc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "amount", Dir: listquery.Asc}, Kind: pagination.ValueNum},
	},
	Filters: []string{"status", "method", "received_from", "received_to", "customer_lead_id", "order_id", "q"},
	URLValues: map[string]listquery.Param{
		"status":           listquery.Enum("cancelled", "pending", "held", "applied", "unapplied", "partly_applied"),
		"method":           listquery.Enum("upi", "neft", "rtgs", "imps", "cash", "card_offline", "order_transfer"),
		"received_from":    listquery.Date(),
		"received_to":      listquery.Date(),
		"customer_lead_id": listquery.ID(),
		"order_id":         listquery.ID(),
	},
}

// salesSorts are the sorts of the quotation and order lists: the placed instant (newest first by default) and the
// document's total, each both ways.
var salesSorts = []listquery.SortOption{
	{Sort: listquery.Sort{Key: "placed", Dir: listquery.Desc}, Kind: pagination.ValueTime},
	{Sort: listquery.Sort{Key: "placed", Dir: listquery.Asc}, Kind: pagination.ValueTime},
	{Sort: listquery.Sort{Key: query.SalesSortAmount, Dir: listquery.Desc}, Kind: pagination.ValueNum},
	{Sort: listquery.Sort{Key: query.SalesSortAmount, Dir: listquery.Asc}, Kind: pagination.ValueNum},
}

// quotationsSpec is GET /orders/quotations (ADR 0089): filtered by state, owner or team, amount, an open approval,
// the customer's name, the document number, one customer and the placed day.
var quotationsSpec = &listquery.ListSpec{
	Key:   pagination.ListOrdersQuotations,
	Route: "GET /api/v1/orders/quotations",
	Sorts: salesSorts,
	Filters: []string{
		"status", "owner", "team", "amount_min", "amount_max", "needs_approval", "customer", "number",
		"customer_lead_id", "placed_from", "placed_to",
	},
	PageKeys: []string{"owner", "team"},
	URLValues: map[string]listquery.Param{
		"status":         listquery.Enum("draft", "approved", "rejected"),
		"needs_approval": listquery.Bool(),
		"amount_min":     savedPaise,
		"amount_max":     savedPaise,
		"placed_from":    listquery.Date(),
		"placed_to":      listquery.Date(),
	},
}

// ordersSpec is GET /orders/orders (ADR 0089): the quotation list's sorts and member, amount, customer and number
// filters, plus invoiced, dispatched and short stock.
var ordersSpec = &listquery.ListSpec{
	Key:   pagination.ListOrdersOrders,
	Route: "GET /api/v1/orders/orders",
	Sorts: salesSorts,
	Filters: []string{
		"status", "owner", "team", "amount_min", "amount_max", "invoiced", "dispatched", "stock", "customer", "number",
		"customer_lead_id", "placed_from", "placed_to",
	},
	PageKeys: []string{"owner", "team"},
	URLValues: map[string]listquery.Param{
		"status": listquery.Enum("quotation_draft", "quotation_approved", "token_paid", "confirmed", "packed", "invoiced",
			"dispatching", "dispatched", "delivered", "complete", "cancelled"),
		"stock":       listquery.Enum("short"),
		"invoiced":    listquery.Bool(),
		"dispatched":  listquery.Bool(),
		"amount_min":  savedPaise,
		"amount_max":  savedPaise,
		"placed_from": listquery.Date(),
		"placed_to":   listquery.Date(),
	},
}

var (
	chequeDateAsc  = listquery.Sort{Key: query.ChequeSortDate, Dir: listquery.Asc}
	chequeDateDesc = listquery.Sort{Key: query.ChequeSortDate, Dir: listquery.Desc}
	chequeAmount   = listquery.Sort{Key: query.ChequeSortAmount, Dir: listquery.Desc}
	// historySorts: the history views offer every sort, newest first by default.
	historySorts = []string{chequeDateDesc.String(), chequeDateAsc.String(), chequeAmount.String()}
)

// chequesSpec is GET /orders/cheques (ADR 0089): filtered by view, cheque date, amount, bank and cheque number prefix,
// one customer and the customer's name.
var chequesSpec = &listquery.ListSpec{
	Key:   pagination.ListOrdersCheques,
	Route: "GET /api/v1/orders/cheques",
	Sorts: []listquery.SortOption{
		{Sort: chequeDateAsc, Kind: pagination.ValueTime},
		{Sort: chequeDateDesc, Kind: pagination.ValueTime},
		{Sort: chequeAmount, Kind: pagination.ValueNum},
	},
	ViewSorts: map[string][]string{
		query.ChequeViewBounced: historySorts, query.ChequeViewCleared: historySorts,
		query.ChequeViewReturned: historySorts, query.ChequeViewSettled: historySorts,
	},
	Filters: []string{"cheque_from", "cheque_to", "amount_min", "amount_max", "bank", "number", "customer", "customer_lead_id"},
	URLValues: map[string]listquery.Param{
		"cheque_from": listquery.Date(),
		"cheque_to":   listquery.Date(),
		"amount_min":  savedPaise,
		"amount_max":  savedPaise,
	},
}

// depositSlipsSpec is GET /orders/deposit-slips (ADR 0089): filtered by bank account, state, the day the slip was made and
// its number.
var depositSlipsSpec = &listquery.ListSpec{
	Key:     pagination.ListOrdersDepositSlips,
	Route:   "GET /api/v1/orders/deposit-slips",
	Sorts:   []listquery.SortOption{{Sort: query.DepositSlipSort, Kind: pagination.ValueTime}},
	Filters: []string{"bank_account", "state", "date_from", "date_to", "number"},
	URLValues: map[string]listquery.Param{
		"bank_account": listquery.ID(), // one of the company's own accounts
		"state":        listquery.Enum("draft", "deposited"),
		"date_from":    listquery.Date(),
		"date_to":      listquery.Date(),
	},
}

// customersSpec is GET /orders/customer-accounts (ADR 0089): oldest open due date first (or most outstanding), filtered by hold,
// over limit and overdue, the owner or team of the customer, and the customer's name, phone or GSTIN.
var customersSpec = &listquery.ListSpec{
	Key:   pagination.ListOrdersCustomerAccounts,
	Route: "GET /api/v1/orders/customer-accounts",
	Sorts: []listquery.SortOption{
		{Sort: query.CustomerAccountSort, Kind: pagination.ValueTime},
		{Sort: query.CustomerOutstandingSort, Kind: pagination.ValueNum},
	},
	Filters:  []string{"hold", "over_limit", "has_overdue", "owner", "team", "customer", "phone", "gstin"},
	PageKeys: []string{"owner", "team"},
	URLValues: map[string]listquery.Param{
		"hold":        listquery.Enum("auto", "on", "off"),
		"over_limit":  listquery.Bool(),
		"has_overdue": listquery.Bool(),
	},
}

// invoicesSpec is GET /orders/invoices (design 1.12): by issue instant, newest first by default. Filtered by the
// invoice number (printed, or its serial), one customer or the customer's name, issue day and money status. The lead
// scope alone narrows by person, so there are no member filters and no page keys.
var invoicesSpec = &listquery.ListSpec{
	Key:   pagination.ListOrdersInvoices,
	Route: "GET /api/v1/orders/invoices",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: query.InvoiceSortIssued, Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: query.InvoiceSortIssued, Dir: listquery.Asc}, Kind: pagination.ValueTime},
	},
	Filters: []string{"number", "customer", "customer_lead_id", "issued_from", "issued_to", "status"},
	URLValues: map[string]listquery.Param{
		"status":           listquery.Enum("open", "overdue", "paid", "cancelled"),
		"issued_from":      listquery.Date(),
		"issued_to":        listquery.Date(),
		"customer_lead_id": listquery.ID(),
	},
}

// approvalsSpec is GET /orders/approvals (ADR 0089), both boxes: oldest first by default, filtered by who asked and the
// day they asked.
var approvalsSpec = &listquery.ListSpec{
	Key:   "orders.approvals",
	Route: "GET /api/v1/orders/approvals",
	Sorts: []listquery.SortOption{
		{Sort: query.ApprovalSortOldest, Kind: pagination.ValueTime},
		{Sort: query.ApprovalSortNewest, Kind: pagination.ValueTime},
	},
	Filters:  []string{"requester", "created_from", "created_to"},
	PageKeys: []string{"requester"},
	URLValues: map[string]listquery.Param{
		"created_from": listquery.Date(),
		"created_to":   listquery.Date(),
	},
}

// salesRegisterSpec is the sales register report: every column sorts it. A saved view keeps its
// period, grouping and comparison, never a person or customer id.
var salesRegisterSpec = &listquery.ListSpec{
	Key:     "reports.sales-register",
	Route:   "GET /api/v1/orders/reports/sales-registers",
	Sorts:   tablehttp.ReportSorts(salesRegisterColumns(0)),
	Filters: []string{"from", "to", "customer_id", "seller_id", "kind", "place_of_supply", "registered", "group", "compare"},
	URLValues: map[string]listquery.Param{
		"from": listquery.Date(), "to": listquery.Date(), "registered": listquery.Bool(), "place_of_supply": listquery.Digits(2),
		"kind":    listquery.Enum(query.RegisterInvoice, query.RegisterCreditNote),
		"group":   listquery.Enum("customer", "seller", "place_of_supply", "document"),
		"compare": listquery.Enum(tablehttp.ComparePreviousPeriod, tablehttp.ComparePreviousYear),
	},
}

// gstr1Spec and gstr3bSpec are the GST returns on screen: a column of any table sorts, the screen
// refusing one its table does not have.
var (
	gstr1Spec = gstReturnSpec("gstr-1", "gstr-1-returns", []string{
		string(query.SectionSummary), string(query.SectionB2B), string(query.SectionB2CL), string(query.SectionB2CS),
		string(query.SectionCDNR), string(query.SectionCDNUR), string(query.SectionNil), string(query.SectionHSNB2B),
		string(query.SectionHSNB2C), string(query.SectionDocs),
	},
		tablehttp.ReportSorts(summaryColumns()), tablehttp.ReportSorts(b2bColumns()), tablehttp.ReportSorts(b2clColumns()),
		tablehttp.ReportSorts(b2csColumns()), tablehttp.ReportSorts(cdnrColumns()), tablehttp.ReportSorts(cdnurColumns()),
		tablehttp.ReportSorts(nilColumns()), tablehttp.ReportSorts(hsnColumns()), tablehttp.ReportSorts(docColumns()))
	gstr3bSpec = gstReturnSpec("gstr-3b", "gstr-3b-returns", []string{section31, section32},
		tablehttp.ReportSorts(row31Columns()), tablehttp.ReportSorts(row32Columns()))
)

func gstReturnSpec(key, path string, sections []string, tables ...[]listquery.SortOption) *listquery.ListSpec {
	var sorts []listquery.SortOption
	for _, o := range slices.Concat(tables...) {
		if !slices.ContainsFunc(sorts, func(have listquery.SortOption) bool { return have.Sort == o.Sort }) {
			sorts = append(sorts, o)
		}
	}
	return &listquery.ListSpec{
		Key: "reports." + key, Route: "GET /api/v1/orders/reports/" + path, Sorts: sorts,
		Filters: []string{"from", "to", "section"},
		URLValues: map[string]listquery.Param{
			"from": listquery.Date(), "to": listquery.Date(), "section": listquery.Enum(sections...),
		},
	}
}

// standardReportSpec is the spec of a PBI-34 report: every column sorts it; a saved view keeps its
// period, grouping and comparison, never a person or customer id.
func standardReportSpec(key, path string, sorts []listquery.SortOption, dimensions ...string) *listquery.ListSpec {
	s := &listquery.ListSpec{
		Key: "reports." + key, Route: "GET /api/v1/orders/reports/" + path, Sorts: sorts,
		Filters: []string{"from", "to", "customer_id", "seller_id", "compare"},
		URLValues: map[string]listquery.Param{
			"from": listquery.Date(), "to": listquery.Date(),
			"compare": listquery.Enum(tablehttp.ComparePreviousPeriod, tablehttp.ComparePreviousYear),
		},
	}
	if len(dimensions) > 0 {
		s.Filters = append(s.Filters, "group")
		s.URLValues["group"] = listquery.Enum(dimensions...)
	}
	return s
}

var (
	salesLinesSpec = standardReportSpec("sales-lines", "sales-lines", tablehttp.ReportSorts(salesLineColumns(0)),
		"customer", "seller", "territory", "place_of_supply", "product", "hsn", "scheme")
	salesBatchesSpec = standardReportSpec("sales-batches", "sales-batches", tablehttp.ReportSorts(salesBatchColumns(0)),
		"batch", "product", "customer")
	scheduledDrugSalesSpec = standardReportSpec("scheduled-drug-sales", "scheduled-drug-sales",
		tablehttp.ReportSorts(scheduledDrugColumns(0)), "product", "batch", "customer")
	collectionsSpec = standardReportSpec("collections", "collections", tablehttp.ReportSorts(collectionColumns(0)),
		"customer", "method")
	ageingSpec          = standardReportSpec("receivable-ageings", "receivable-ageings", tablehttp.ReportSorts(ageingColumns(0)), "customer", "bucket")
	approvalsReportSpec = standardReportSpec("discounts-write-offs", "discounts-write-offs",
		tablehttp.ReportSorts(approvalReportColumns(0)), "customer", "kind", "state")
	chequeBouncesSpec = standardReportSpec("cheque-bounces", "cheque-bounces", tablehttp.ReportSorts(chequeBounceColumns(0)), "customer")
)
