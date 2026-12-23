package listquery

import (
	"regexp"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// ListSpec is a list's declaration: its key in the one list-key namespace, the route it is served at,
// the sorts it offers, the sorts a view served by its own statement narrows them to, the query keys
// it reads and the member page-state keys a saved view may store for it. A module's ports package
// returns its specs from `ListSpecs()`; `internal/host/listregistry` assembles every list's once, and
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
	// "created_to"), an owner filter both "owner" and "team", a search its "q" or "phone". Its parsers read
	// no other key.
	Filters []string
	// PageKeys are the member page-state keys a saved view may store for this list ("owner", "team",
	// "seller", "reports_to", ...): each snake_case and one of the list's own Filters, holding membership
	// ids only, never a typed text or phone. Saved views validate a stored page payload against them.
	PageKeys []string
	// URLValues are the filters a saved view may store as URL parameters, each with the kind its
	// values must be. A filter absent here is never stored: typed text, personal data, a free
	// facet and a person or record list that may hold a person stay out.
	URLValues map[string]Param

	// self and sum are the seal ([Seal]): the spec's own address and its content's fingerprint, taken
	// when it was sealed. A copy carries another's address; a change, another fingerprint.
	self *ListSpec
	sum  uint64
}

// SortOption is one offered sort and the kind of value its cursor carries.
type SortOption struct {
	Sort Sort
	Kind pagination.ValueKind
}

// sortValues are the offered sorts as their wire values ("key:dir"), in the spec's order: the
// list's OpenAPI `sort` enum and the invalid_sort detail. Unexported: every exported reader of a spec
// checks its seal first (TestFilters_OnlyASpecReadsTheQuery); the registry's declaration checks derive
// the same values from Sorts.
func (s *ListSpec) sortValues() []string {
	out := make([]string, len(s.Sorts))
	for i, o := range s.Sorts {
		out[i] = o.Sort.String()
	}
	return out
}

// ReportsModule is the namespace a report registers its key in, from whichever module serves it:
// "reports.<kebab-key>" ("reports.sales-by-rep").
const ReportsModule = "reports"

var (
	listKeyRE   = regexp.MustCompile(`^[a-z][a-z0-9]*\.[a-z][a-z0-9]*(?:_[a-z0-9]+)*$`)
	reportKeyRE = regexp.MustCompile(`^reports\.[a-z0-9]+(?:-[a-z0-9]+)*$`)
)

// ValidKey reports whether key has the form of the one list-key namespace: "<module>.<list>", the
// list in snake case ("crm.follow_ups"), or a report's "reports.<kebab-key>" ("reports.sales-by-rep").
func ValidKey(key string) bool {
	if module, _, _ := strings.Cut(key, "."); module == ReportsModule {
		return reportKeyRE.MatchString(key)
	}
	return listKeyRE.MatchString(key)
}
