package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// ListSpecs are the orders module's lists in the one list-key namespace (ADR 0089, list sort and
// filter): each list's key, route, offered sorts, view sorts, filters and saved-view page keys, plus
// any report it serves ("reports.<kebab-key>"). cmd/internal/listregistry assembles every module's;
// TestListSpecs_MatchOpenAPISortEnums holds each routed one to its OpenAPI operation. Each spec is
// one unexported package var here, answered as the same pointer on every call: the registry seals it
// at startup and the list's handlers parse through it (listquery.Seal). Its other lists join as they
// adopt the shared grammar.
func ListSpecs() []*listquery.ListSpec { return []*listquery.ListSpec{receiptsSpec} }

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
