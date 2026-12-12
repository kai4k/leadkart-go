package client

import "slices"

// Route is one workbook sheet kind's bulk route (POST) as this client calls it.
type Route struct {
	Kind string
	Path string
}

// routes is the client's own route table (design 2026-12-12 §4.9: the route table left common),
// one per workbook v1 sheet kind, pinned to api/openapi.yaml by TestRoutes_MatchTheSpec. The Open
// bills sheet keeps one route, now the customers' opening-receivables one, until it is split by party kind (Task X3).
var routes = []Route{
	{Kind: "suppliers", Path: "/api/v1/purchase/suppliers/bulk"},
	{Kind: "products", Path: "/api/v1/inventory/products/bulk"},
	{Kind: "batches", Path: "/api/v1/inventory/batches/bulk"},
	{Kind: "customer_accounts", Path: "/api/v1/orders/customer-accounts/bulk"},
	{Kind: "opening_bills", Path: "/api/v1/orders/opening-receivables/bulk"},
}

// Routes is the client's route table, a fresh copy.
func Routes() []Route { return slices.Clone(routes) }

// PathOf is the bulk route of the sheet kind; false for a kind the client does not land.
func PathOf(kind string) (string, bool) {
	for _, r := range routes {
		if r.Kind == kind {
			return r.Path, true
		}
	}
	return "", false
}
