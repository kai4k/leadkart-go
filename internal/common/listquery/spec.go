package listquery

import "github.com/leadkart/leadkart-go/internal/common/pagination"

// ListSpec is a list's declaration: its key in the one list-key namespace, the route it is served at,
// the sorts it offers, the sorts a view served by its own statement narrows them to, the query keys
// it reads and the member page-state keys a saved view may store for it. A module's ports package
// returns its specs from `ListSpecs()`; `cmd/internal/listregistry` assembles every list's once, and
// an architecture test holds each one to its OpenAPI operation.
type ListSpec struct {
	// Key is "<module>.<list>" ("crm.leads", "crm.follow_ups"): the one list-key namespace of Go,
	// the web's ListConfig.key, saved views and exports.
	Key string
	// Route is the OpenAPI operation the spec is checked against ("GET /api/v1/crm/leads"); "" for a
	// web-only list, registered by key alone.
	Route string
	// Sorts are the offered sorts; the first is the default.
	Sorts []SortOption
	// ViewSorts maps a view served by its own statement (a path segment or a `view=` value) to the
	// sort values ("key:dir") it offers, its first the view's default; a view absent here offers
	// every sort.
	ViewSorts map[string][]string
	// Filters are the query keys the list reads; a range lists both of its keys ("created_from",
	// "created_to").
	Filters []string
	// PageKeys are the member page-state keys ("owner", "team", "requester", "assignee") a saved view
	// may store for this list; never a typed text or phone.
	PageKeys []string
}

// SortOption is one offered sort and the kind of value its cursor carries.
type SortOption struct {
	Sort Sort
	Kind pagination.ValueKind
}

// SortValues are the offered sorts as their wire values ("key:dir"), in the spec's order: the
// list's OpenAPI `sort` enum.
func (s ListSpec) SortValues() []string {
	out := make([]string, len(s.Sorts))
	for i, o := range s.Sorts {
		out[i] = o.Sort.String()
	}
	return out
}
