package client

import (
	"slices"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
)

// Route is one bulk-import kind's bulk route (POST) as this client calls it.
type Route struct {
	Kind string
	Path string
}

// table is the client's route table (design 2026-12-12 §4.9: the route table left common): one route
// per kind the workbook v1 sheets land as, in link order, as the layout names them and pinned to
// api/openapi.yaml by TestRoutes_MatchTheSpec.
var table = build()

func build() []Route {
	var out []Route
	for _, s := range workbook.V1() {
		for _, k := range s.Kinds {
			out = append(out, Route{Kind: k.Kind, Path: k.Path})
		}
	}
	return out
}

// Routes is a fresh copy of the table.
func Routes() []Route { return slices.Clone(table) }

// PathOf is the bulk route of the kind; false for a kind the client does not land.
func PathOf(kind string) (string, bool) {
	for _, r := range table {
		if r.Kind == kind {
			return r.Path, true
		}
	}
	return "", false
}
