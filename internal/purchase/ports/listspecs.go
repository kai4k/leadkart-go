package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// ListSpecs are the purchase module's lists in the one list-key namespace (ADR 0089, list sort and
// filter): each list's key, route, offered sorts, view sorts, filters and saved-view page keys, plus
// any report it serves ("reports.<kebab-key>"). internal/host/listregistry assembles every module's;
// TestListSpecs_MatchOpenAPISortEnums holds each routed one to its OpenAPI operation. Each spec is
// one unexported package var here, answered as the same pointer on every call: the registry seals it
// at startup and the list's handlers parse through it (listquery.Seal). Its lists join as they adopt
// the shared grammar.
func ListSpecs() []*listquery.ListSpec { return []*listquery.ListSpec{paymentsSpec} }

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
