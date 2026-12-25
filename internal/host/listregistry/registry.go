// Package listregistry is the one registry of list keys (ADR 0089, list sort and filter): every
// module's ports `ListSpecs()` plus the web-only lists, registered by key alone. A key names one list
// for Go, the web's ListConfig.key, saved views and exports. A report registers here the same way, as
// "reports.<kebab-key>" in the ListSpecs of the module that serves it.
//
// The composition root hands [SavedViewKeys] to Identity's saved views, so Identity imports no module.
// TestListSpecs_KeysAreUnique holds the keys to their form and namespace, and
// TestListSpecs_MatchOpenAPISortEnums each routed spec to its OpenAPI operation;
// TestArch_EveryListSpecsIsRegistered holds every module's ListSpecs to this file. cmd/api, the
// binary that serves lists, [Seal]s every registered spec while it wires, before it serves (ADR 0089 §4);
// cmd/worker seals too, for the lists' export files (TestArch_WorkerLinksNoPortsPackage).
package listregistry

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	analyticsports "github.com/leadkart/leadkart-go/internal/analytics/ports"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
	importsports "github.com/leadkart/leadkart-go/internal/imports/ports"
	inventoryports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	notificationsports "github.com/leadkart/leadkart-go/internal/notifications/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	peopleports "github.com/leadkart/leadkart-go/internal/people/ports"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
	tasksports "github.com/leadkart/leadkart-go/internal/tasks/ports"
)

// module is one module's lists: its name is the namespace its keys live in (or reports).
type module struct {
	name  string
	specs func() []*listquery.ListSpec
}

// modules are every module that declares lists, in the order All answers them.
var modules = []module{
	{"analytics", analyticsports.ListSpecs},
	{"crm", crmports.ListSpecs},
	{"orders", ordersports.ListSpecs},
	{"inventory", inventoryports.ListSpecs},
	{"dispatch", dispatchports.ListSpecs},
	{"purchase", purchaseports.ListSpecs},
	{"identity", identityports.ListSpecs},
	{"people", peopleports.ListSpecs},
	{"tasks", tasksports.ListSpecs},
	{"notifications", notificationsports.ListSpecs},
	{"imports", importsports.ListSpecs},
	{"platform", platformports.ListSpecs},
}

// webOnly are the lists with no Go list route, registered by key so saved views and the web's
// contract know them: the targets board (a team filter in page state) and the notifications inbox.
// The OpenAPI document repeats their keys as its top-level x-web-only-lists.
var webOnly = []*listquery.ListSpec{
	{Key: "targets.targets", Filters: []string{"team"}, PageKeys: []string{"team"}},
	{Key: "notifications.inbox"},
}

// textFilters are the query keys that take typed text or personal data, whichever list reads
// them: no spec may declare a url value kind for one.
var textFilters = []string{"q", "search", "phone", "name", "gstin", "email", "docket", "customer", "maker"}

// ViewKeys is what a saved view may store for one list.
type ViewKeys struct {
	// URL are the spec's url values: the filters stored as URL parameters, each with its kind.
	URL map[string]listquery.Param
	// Page are the spec's page keys.
	Page []string
	// Sorts are the offered sorts ("key:dir").
	Sorts []string
}

// pageKeyRE is the form of a page-state key: snake_case, as the filter it names.
var pageKeyRE = regexp.MustCompile(`^[a-z][a-z0-9]*(?:_[a-z0-9]+)*$`)

// All is every registered list: each module's ListSpecs, then the web-only lists.
func All() []*listquery.ListSpec { return all(modules, webOnly) }

// WebOnly is the lists registered by key alone.
func WebOnly() []*listquery.ListSpec { return slices.Clone(webOnly) }

// SavedViewKeys maps every registered list key to what a saved view may store for it: the closed set
// Identity's saved views accept. It reads only live specs, as every parser does: called before
// [Seal], or with a spec changed since, it answers nothing and listquery.ErrSpecNotRegistered naming
// each such list and the reason.
func SavedViewKeys() (map[string]ViewKeys, error) { return sealedViewKeys(modules, webOnly) }

func sealedViewKeys(mods []module, web []*listquery.ListSpec) (map[string]ViewKeys, error) {
	var errs []error
	for _, s := range all(mods, web) {
		errs = append(errs, listquery.Sealed(s))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("listregistry: saved view keys: %w", err)
	}
	return viewKeys(mods, web), nil
}

// Seal seals every registered list (listquery.Seal): each module's ListSpecs and the web-only lists. A
// binary that reads lists calls it while it wires, before it serves; a list parses only through its
// sealed instance. Sealing again is a no-op. It refuses a ListSpecs that answers a new spec on each
// call (the one a handler holds would never be the sealed one) and two specs with one key. Then the
// sealed keys must be exactly the registered ones: a spec sealed anywhere else (an init, a handler's
// constructor) was never registered, so it escaped the key namespace, OpenAPI and saved-view checks,
// and Seal refuses it, naming its key; TestArch_EveryListSpecsIsRegistered keeps listquery.Seal out of
// every other production source.
func Seal() error { return seal(modules, webOnly, listquery.Seal, listquery.SealedKeys) }

// seal is Seal over mods and web, sealing through sealOne and reading the sealed keys from sealedKeys:
// listquery's process-wide seal in production, a test's own for the fake registries.
func seal(mods []module, web []*listquery.ListSpec, sealOne func(*listquery.ListSpec) error, sealedKeys func() []string) error {
	var errs []error
	for _, m := range mods {
		once, again := m.specs(), m.specs()
		if !slices.Equal(once, again) {
			errs = append(errs, fmt.Errorf("%s: ListSpecs answers a new spec on each call; declare each spec once, a package var in its listspecs.go", m.name))
			continue
		}
		for _, s := range once {
			errs = append(errs, sealOne(s))
		}
	}
	for _, s := range web {
		errs = append(errs, sealOne(s))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return sealedExactly(all(mods, web), sealedKeys())
}

// sealedExactly refuses a sealed key no registered spec holds, and a registered spec left unsealed.
func sealedExactly(registered []*listquery.ListSpec, sealedKeys []string) error {
	keys := make(map[string]bool, len(registered))
	for _, s := range registered {
		keys[s.Key] = true
	}
	var errs []error
	for _, k := range sealedKeys {
		if !keys[k] {
			errs = append(errs, fmt.Errorf("listregistry: %q sealed outside the registry: only internal/host/listregistry seals; register the list in its module's ListSpecs", k))
		}
		delete(keys, k)
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		errs = append(errs, fmt.Errorf("listregistry: %q registered but not sealed", k))
	}
	return errors.Join(errs...)
}

func all(mods []module, web []*listquery.ListSpec) []*listquery.ListSpec {
	var out []*listquery.ListSpec
	for _, m := range mods {
		out = append(out, m.specs()...)
	}
	return append(out, web...)
}

func viewKeys(mods []module, web []*listquery.ListSpec) map[string]ViewKeys {
	out := map[string]ViewKeys{}
	for _, s := range all(mods, web) {
		k := ViewKeys{URL: maps.Clone(s.URLValues), Page: slices.Clone(s.PageKeys)}
		for _, o := range s.Sorts {
			k.Sorts = append(k.Sorts, o.Sort.String())
		}
		out[s.Key] = k
	}
	return out
}

// problems is every way the registry breaks the one namespace: a key not of the form
// <module>.<list> (a report's reports.<kebab-key>), a key registered twice, a web-only list with a
// route, and each spec's own problems (specProblems).
func problems(mods []module, web []*listquery.ListSpec) []string {
	var out []string
	seen := map[string]bool{}
	check := func(owner string, s *listquery.ListSpec) {
		switch {
		case !listquery.ValidKey(s.Key):
			out = append(out, fmt.Sprintf("%q is not <module>.<list> (a report: reports.<kebab-key>)", s.Key))
		case seen[s.Key]:
			out = append(out, s.Key+": registered twice")
		default:
			seen[s.Key] = true
			out = append(out, specProblems(owner, s)...)
		}
	}
	for _, m := range mods {
		for _, s := range m.specs() {
			check(m.name, s)
		}
	}
	for _, s := range web {
		if s.Route != "" {
			out = append(out, s.Key+": a web-only list has no route")
		}
		check("", s)
	}
	return out
}

// specProblems is one well-formed spec's problems: a module's key outside its namespace (its own or
// reports), a page key not snake_case, listed twice or not one of the spec's own filters, a url key that is not a
// filter, is page state or typed text, or has no kind, a sort offered twice, a routed module list with no
// sort, and a view that offers no sort or a sort the list does not offer. owner is "" for a web-only list.
func specProblems(owner string, s *listquery.ListSpec) []string {
	var out []string
	if ns, _, _ := strings.Cut(s.Key, "."); owner != "" && ns != owner && ns != listquery.ReportsModule {
		out = append(out, fmt.Sprintf("%s: registered by %s, outside its namespace", s.Key, owner))
	}
	for i, k := range s.PageKeys {
		switch {
		case !pageKeyRE.MatchString(k):
			out = append(out, fmt.Sprintf("%s: page key %q is not snake_case", s.Key, k))
		case slices.Contains(s.PageKeys[:i], k):
			out = append(out, fmt.Sprintf("%s: page key %q listed twice", s.Key, k))
		case !slices.Contains(s.Filters, k):
			out = append(out, fmt.Sprintf("%s: page key %q is not one of the list's filters %v", s.Key, k, s.Filters))
		}
	}
	out = append(out, urlKeyProblems(s)...)
	values := sortValues(s)
	for i, v := range values {
		if slices.Contains(values[:i], v) {
			out = append(out, fmt.Sprintf("%s: sort %s offered twice", s.Key, v))
		}
	}
	if owner != "" && s.Route != "" && len(s.Sorts) == 0 {
		out = append(out, s.Key+": a routed list offers at least one sort")
	}
	for _, view := range slices.Sorted(maps.Keys(s.ViewSorts)) {
		if len(s.ViewSorts[view]) == 0 {
			out = append(out, fmt.Sprintf("%s: view %q offers no sort", s.Key, view))
		}
		for _, v := range s.ViewSorts[view] {
			if !slices.Contains(values, v) {
				out = append(out, fmt.Sprintf("%s: view %q offers %s, which the list does not", s.Key, view, v))
			}
		}
	}
	return out
}

// urlKeyProblems is s's url keys that are not filters, are page state or typed text, or have no kind.
func urlKeyProblems(s *listquery.ListSpec) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(s.URLValues)) {
		switch {
		case !slices.Contains(s.Filters, k):
			out = append(out, fmt.Sprintf("%s: url key %q is not one of the list's filters %v", s.Key, k, s.Filters))
		case slices.Contains(s.PageKeys, k), slices.Contains(textFilters, k):
			out = append(out, fmt.Sprintf("%s: url key %q is page state or typed text", s.Key, k))
		case !s.URLValues[k].IsDeclared():
			out = append(out, fmt.Sprintf("%s: url key %q has no value kind", s.Key, k))
		}
	}
	return out
}

// sortValues are s's offered sorts as their wire values ("key:dir"), in the spec's order: what its
// views may offer and its OpenAPI `sort` enum. The registry reads them from the declaration, sealed or
// not: it checks the declarations themselves.
func sortValues(s *listquery.ListSpec) []string {
	out := make([]string, len(s.Sorts))
	for i, o := range s.Sorts {
		out[i] = o.Sort.String()
	}
	return out
}
