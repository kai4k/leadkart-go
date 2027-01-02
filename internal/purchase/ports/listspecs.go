package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

// ListSpecs are the purchase module's lists in the one list-key namespace (ADR 0089, list sort and
// filter): each list's key, route, offered sorts, view sorts, filters and saved-view page keys, plus
// any report it serves ("reports.<kebab-key>"). internal/host/listregistry assembles every module's;
// TestListSpecs_MatchOpenAPISortEnums holds each routed one to its OpenAPI operation. Each spec is
// one unexported package var here, answered as the same pointer on every call: the registry seals it
// at startup and the list's handlers parse through it (listquery.Seal). Its lists join as they adopt
// the shared grammar.
func ListSpecs() []*listquery.ListSpec {
	return []*listquery.ListSpec{paymentsSpec, purchaseRegisterSpec, purchaseLinesSpec, msmeSpec, itcSummarySpec}
}

// paymentsSpec is GET /purchase/payments (AC3b part 3): the payment's date (paid_on, its default, newest first) and its
// amount, each both ways. The supplier's name is no sort: a name is another table's column, so no index of the payments
// can serve it. Filters: status, method, a paid_on range, one supplier (a record id), and q, a prefix search over the
// payment's number (PAY-0042) and reference and over the suppliers whose name starts with it. There is no member filter and
// no scope: the company's payments are one list, so there are no page keys.
var paymentsSpec = &listquery.ListSpec{
	Key:   pagination.ListPurchasePayments,
	Route: "GET /api/v1/purchase/payments",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "date", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "date", Dir: listquery.Asc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "amount", Dir: listquery.Desc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "amount", Dir: listquery.Asc}, Kind: pagination.ValueNum},
	},
	Filters: []string{"status", "method", "paid_from", "paid_to", "supplier_id", "q"},
	URLValues: map[string]listquery.Param{
		"status":      listquery.Enum("cancelled", "applied", "unapplied", "partly_applied"),
		"method":      listquery.Enum("neft", "rtgs", "upi", "cheque", "cash"),
		"paid_from":   listquery.Date(),
		"paid_to":     listquery.Date(),
		"supplier_id": listquery.ID(),
	},
}

// payablesSpec only tells the payables export's audit which filters the list takes. The list has one order (due date)
// and no `sort`, so it is not in [ListSpecs].
var payablesSpec = &listquery.ListSpec{
	Key:     pagination.ListPurchasePayables,
	Filters: []string{"bucket", "supplier_id", "missing", "as_of"},
}

// purchaseRegisterSpec is the purchase register report: every column sorts it. A saved view keeps
// its period, filters, grouping and comparison, never a supplier id.
var purchaseRegisterSpec = &listquery.ListSpec{
	Key:     "reports.purchase-register",
	Route:   "GET /api/v1/purchase/reports/purchase-registers",
	Sorts:   tablehttp.ReportSorts(purchaseRegisterColumns(0)),
	Filters: []string{"from", "to", "supplier_id", "kind", "itc", "rate_bps", "group", "compare"},
	URLValues: map[string]listquery.Param{
		"from": listquery.Date(), "to": listquery.Date(), "rate_bps": listquery.Number(0, 10_000),
		"kind":    listquery.Enum(query.RegisterBill, query.RegisterDebitNote),
		"itc":     listquery.Enum("eligible", "ineligible"),
		"group":   listquery.Enum("supplier", "document", "rate"),
		"compare": listquery.Enum(tablehttp.ComparePreviousPeriod, tablehttp.ComparePreviousYear),
	},
}

// purchaseLinesSpec is the purchase lines report, a report like [purchaseRegisterSpec].
var purchaseLinesSpec = &listquery.ListSpec{
	Key:     "reports.purchase-lines",
	Route:   "GET /api/v1/purchase/reports/purchase-lines",
	Sorts:   tablehttp.ReportSorts(purchaseLinesColumns(0)),
	Filters: []string{"from", "to", "supplier_id", "item_kind", "group", "compare"},
	URLValues: map[string]listquery.Param{
		"from": listquery.Date(), "to": listquery.Date(),
		"item_kind": listquery.Enum(string(goodsreceipt.LineProduct), string(goodsreceipt.LineMaterial)),
		"group":     listquery.Enum("item", "hsn"),
		"compare":   listquery.Enum(tablehttp.ComparePreviousPeriod, tablehttp.ComparePreviousYear),
	},
}

// msmeSpec is the MSME outstanding report, a report like [purchaseRegisterSpec].
var msmeSpec = &listquery.ListSpec{
	Key:     "reports.msme-outstandings",
	Route:   "GET /api/v1/purchase/reports/msme-outstandings",
	Sorts:   tablehttp.ReportSorts(msmeColumns(0)),
	Filters: []string{"from", "to", "supplier_id", "category", "overdue_only", "group", "compare"},
	URLValues: map[string]listquery.Param{
		"from": listquery.Date(), "to": listquery.Date(), "overdue_only": listquery.Bool(),
		"category": listquery.Enum("micro", "small"),
		"group":    listquery.Enum("supplier", "category"),
		"compare":  listquery.Enum(tablehttp.ComparePreviousPeriod, tablehttp.ComparePreviousYear),
	},
}

// itcSummarySpec is the ITC summary report, a report like [purchaseRegisterSpec] with no grouping.
var itcSummarySpec = &listquery.ListSpec{
	Key:     "reports.itc-summary",
	Route:   "GET /api/v1/purchase/reports/itc-summaries",
	Sorts:   tablehttp.ReportSorts(itcSummaryColumns(0)),
	Filters: []string{"from", "to"},
	URLValues: map[string]listquery.Param{
		"from": listquery.Date(), "to": listquery.Date(),
	},
}

// The specs below, like [payablesSpec], only tell an export's audit which filters its list takes.
var (
	suppliersSpec       = &listquery.ListSpec{Key: pagination.ListPurchaseSuppliers, Filters: []string{"active", "kind", "missing", "q"}}
	purchaseOrdersSpec  = &listquery.ListSpec{Key: pagination.ListPurchaseOrders, Filters: []string{"view", "supplier_id", "date_from", "date_to", "q"}}
	goodsReceiptsSpec   = &listquery.ListSpec{Key: pagination.ListPurchaseReceipts, Filters: []string{"to_bill", "supplier_id", "status", "date_from", "date_to", "q"}}
	billsSpec           = &listquery.ListSpec{Key: pagination.ListPurchaseBills, Filters: []string{"supplier_id", "status", "bill_from", "bill_to", "q"}}
	debitNotesSpec      = &listquery.ListSpec{Key: pagination.ListPurchaseDebitNotes, Filters: []string{"supplier_id", "q"}}
	materialsSpec       = &listquery.ListSpec{Key: pagination.ListPurchaseMaterials, Filters: []string{"active"}}
	jobWorkChallansSpec = &listquery.ListSpec{Key: pagination.ListPurchaseJobWork, Filters: []string{"job_worker_id", "open", "return_due", "q"}}
)
