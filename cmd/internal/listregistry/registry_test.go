package listregistry

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

func offered(values ...string) []listquery.SortOption {
	out := make([]listquery.SortOption, 0, len(values))
	for _, v := range values {
		key, dir, _ := strings.Cut(v, ":")
		out = append(out, listquery.SortOption{Sort: listquery.Sort{Key: key, Dir: listquery.Dir(dir)}, Kind: pagination.ValueTime})
	}
	return out
}

func mod(name string, specs ...*listquery.ListSpec) module {
	return module{name: name, specs: func() []*listquery.ListSpec { return specs }}
}

// The real registry: every key well formed, in its module's namespace (or reports), and unique.
func TestListSpecs_KeysAreUnique(t *testing.T) {
	t.Parallel()
	if got := problems(modules, webOnly); len(got) != 0 {
		t.Fatalf("the list registry:\n  %s", strings.Join(got, "\n  "))
	}
	keys := map[string]bool{}
	for _, s := range All() {
		keys[s.Key] = true
	}
	for _, k := range []string{"targets.targets", "notifications.inbox"} {
		if !keys[k] {
			t.Errorf("All() lacks the web-only list %s", k)
		}
	}

	// The fixtures prove each refusal.
	leads := &listquery.ListSpec{Key: "crm.leads", Route: "GET /api/v1/crm/leads", Sorts: offered("created:desc", "name:asc"), Filters: []string{"stage", "owner", "team"}, PageKeys: []string{"owner", "team"}}
	for _, tc := range []struct {
		name    string
		mods    []module
		webOnly []*listquery.ListSpec
		want    []string // a substring of each problem, in order
	}{
		{"a clean registry", []module{mod("crm", leads)}, []*listquery.ListSpec{{Key: "targets.targets", Filters: []string{"team"}, PageKeys: []string{"team"}}}, nil},
		{"a repeated key", []module{mod("crm", leads), mod("crm", leads)}, nil, []string{"crm.leads: registered twice"}},
		{"a web-only key repeating a module's", []module{mod("crm", leads)}, []*listquery.ListSpec{{Key: "crm.leads"}}, []string{"crm.leads: registered twice"}},
		{"a malformed key", []module{mod("crm", &listquery.ListSpec{Key: "crm.Leads", Sorts: offered("created:desc")})}, nil, []string{`"crm.Leads" is not <module>.<list>`}},
		{"an empty key", []module{mod("crm", &listquery.ListSpec{Sorts: offered("created:desc")})}, nil, []string{`"" is not <module>.<list>`}},
		{"another module's namespace", []module{mod("orders", leads)}, nil, []string{"crm.leads: registered by orders"}},
		{"a page key the list does not filter by", []module{mod("crm", &listquery.ListSpec{Key: "crm.leads", Sorts: offered("created:desc"), Filters: []string{"owner"}, PageKeys: []string{"owner", "phone"}})}, nil, []string{`crm.leads: page key "phone" is not one of the list's filters`}},
		{"a page key not in snake case", []module{mod("crm", &listquery.ListSpec{Key: "crm.leads", Sorts: offered("created:desc"), Filters: []string{"reportsTo"}, PageKeys: []string{"reportsTo"}})}, nil, []string{`crm.leads: page key "reportsTo" is not snake_case`}},
		{"a page key listed twice", []module{mod("crm", &listquery.ListSpec{Key: "crm.leads", Sorts: offered("created:desc"), Filters: []string{"owner"}, PageKeys: []string{"owner", "owner"}})}, nil, []string{`crm.leads: page key "owner" listed twice`}},
		{"a web-only page key it does not filter by", nil, []*listquery.ListSpec{{Key: "targets.targets", PageKeys: []string{"team"}}}, []string{`targets.targets: page key "team" is not one of the list's filters`}},
		{"a repeated sort", []module{mod("crm", &listquery.ListSpec{Key: "crm.leads", Sorts: offered("created:desc", "created:desc")})}, nil, []string{"crm.leads: sort created:desc offered twice"}},
		{"a routed list with no sort", []module{mod("crm", &listquery.ListSpec{Key: "crm.leads", Route: "GET /api/v1/crm/leads"})}, nil, []string{"crm.leads: a routed list offers at least one sort"}},
		{"a view sort the list does not offer", []module{mod("crm", &listquery.ListSpec{Key: "crm.leads", Sorts: offered("created:desc"), ViewSorts: map[string][]string{"handover": {"name:asc"}}})}, nil, []string{`crm.leads: view "handover" offers name:asc`}},
		{"a view that offers nothing", []module{mod("crm", &listquery.ListSpec{Key: "crm.leads", Sorts: offered("created:desc"), ViewSorts: map[string][]string{"handover": nil}})}, nil, []string{`crm.leads: view "handover" offers no sort`}},
		{"a web-only list with a route", nil, []*listquery.ListSpec{{Key: "targets.targets", Route: "GET /api/v1/sales-targets"}}, []string{"targets.targets: a web-only list has no route"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := problems(tc.mods, tc.webOnly)
			if len(got) != len(tc.want) {
				t.Fatalf("problems %q, want %d matching %q", got, len(tc.want), tc.want)
			}
			for i, w := range tc.want {
				if !strings.Contains(got[i], w) {
					t.Errorf("problem %d = %q, want it to say %q", i, got[i], w)
				}
			}
		})
	}
}

// A report registers through a module's ListSpecs like any list: "reports.<kebab-key>", its sorts
// and page keys declared the same way, and in PageKeys for saved views. A malformed one is refused.
func TestListSpecs_AReportKeyRegisters(t *testing.T) {
	t.Parallel()
	report := &listquery.ListSpec{Key: "reports.sales-by-rep", Route: "GET /api/v1/reports/sales-by-rep", Sorts: offered("amount:desc"), Filters: []string{"owner", "team"}, PageKeys: []string{"owner", "team"}}
	mods := []module{mod("orders", report)}
	if got := problems(mods, nil); len(got) != 0 {
		t.Fatalf("a well-formed report: %q", got)
	}
	if got := viewKeys(mods, nil)["reports.sales-by-rep"].Page; !slices.Equal(got, []string{"owner", "team"}) {
		t.Fatalf("page keys[reports.sales-by-rep] = %v", got)
	}
	if got := all(mods, nil); len(got) != 1 || got[0].Key != report.Key {
		t.Fatalf("all = %v", got)
	}
	for _, bad := range []string{"reports.sales_by_rep", "reports.Sales-by-rep", "reports.sales--by-rep", "reports."} {
		r := *report
		r.Key = bad
		got := problems([]module{mod("orders", &r)}, nil)
		if len(got) != 1 || !strings.Contains(got[0], "is not <module>.<list>") {
			t.Errorf("report key %q: problems %q, want it refused as malformed", bad, got)
		}
	}
}

// A page key is any snake_case member filter the list itself reads: reports' sellers and members,
// the people lists' members, managers and reports-to; never a key outside the spec's own filters.
func TestListSpecs_PageKeysAreTheListsOwnFilters(t *testing.T) {
	t.Parallel()
	for _, s := range []*listquery.ListSpec{
		{Key: "reports.sales-by-rep", Route: "GET /api/v1/reports/sales-by-rep", Sorts: offered("amount:desc"),
			Filters: []string{"seller", "member", "period_from", "period_to"}, PageKeys: []string{"seller", "member"}},
		{Key: "identity.people", Route: "GET /api/v1/users", Sorts: offered("name:asc"),
			Filters: []string{"member", "manager", "reports_to", "status"}, PageKeys: []string{"member", "manager", "reports_to"}},
	} {
		if got := problems([]module{mod("identity", s)}, nil); len(got) != 0 {
			t.Errorf("%s: problems %q", s.Key, got)
		}
		if got := viewKeys([]module{mod("identity", s)}, nil)[s.Key].Page; !slices.Equal(got, s.PageKeys) {
			t.Errorf("%s: page keys = %v, want %v", s.Key, got, s.PageKeys)
		}
	}
	people := &listquery.ListSpec{Key: "identity.people", Sorts: offered("name:asc"), Filters: []string{"member"}, PageKeys: []string{"member", "manager"}}
	got := problems([]module{mod("identity", people)}, nil)
	if len(got) != 1 || !strings.Contains(got[0], `page key "manager" is not one of the list's filters`) {
		t.Fatalf("a page key outside the filters: %q", got)
	}
}

// Round 4: Seal seals every registered spec, each module's and the web-only ones, before a binary
// serves; sealing again is a no-op. A list parses only through its sealed instance.
func TestSeal_EveryRegisteredSpecIsSealed(t *testing.T) {
	t.Parallel()
	for range 2 {
		if err := Seal(); err != nil {
			t.Fatalf("Seal: %v", err)
		}
	}
	specs := All()
	if len(specs) == 0 {
		t.Fatal("All() is empty: nothing to prove sealed")
	}
	for _, s := range specs {
		if err := listquery.Sealed(s); err != nil {
			t.Errorf("after Seal: %v", err)
		}
	}
	pages, err := SavedViewKeys()
	if err != nil {
		t.Fatalf("SavedViewKeys after Seal: %v", err)
	}
	if got := pages["targets.targets"].Page; !slices.Equal(got, []string{"team"}) {
		t.Errorf("SavedViewKeys()[targets.targets].Page = %v, want [team]", got)
	}
}

// Round 5 (re-review 4, M-2): page keys reach saved views only from live specs. A spec never sealed,
// or changed since its seal, is refused like a parser refuses it (ErrSpecNotRegistered, naming the key
// and the reason), and nothing is answered: a mutated spec's page keys never reach saved views.
func TestPageKeys_RefusesASpecNotLive(t *testing.T) {
	t.Parallel()
	unsealed := &listquery.ListSpec{Key: "regtest.unsealed", Filters: []string{"owner"}, PageKeys: []string{"owner"}}
	got, err := sealedViewKeys([]module{mod("regtest", unsealed)}, nil)
	if !errors.Is(err, listquery.ErrSpecNotRegistered) || !strings.Contains(err.Error(), `"regtest.unsealed" unsealed`) || got != nil {
		t.Fatalf("page keys of an unsealed spec: %v, %v; want ErrSpecNotRegistered naming it, and nothing", got, err)
	}
}

// fakeSeals is a seal of its own for the fake registries, one per test: the real seal is
// process-wide, so a fake key sealed there would collide with the same test's next run (-count) and
// be a stray to the real Seal. It refuses a second instance of a key, as listquery.Seal does.
type fakeSeals map[string]*listquery.ListSpec

func (f fakeSeals) seal(s *listquery.ListSpec) error {
	if p, taken := f[s.Key]; taken && p != s {
		return fmt.Errorf("listquery: %q is sealed by another spec: one instance per key", s.Key)
	}
	f[s.Key] = s
	return nil
}

func (f fakeSeals) keys() []string { return slices.Sorted(maps.Keys(f)) }

// What can never be live is refused when the binary seals, before it serves: a ListSpecs that answers
// a new instance on each call (the handler's would never be the sealed one), and two instances with
// one key. A stable registry seals every spec it holds, each module's and the web-only ones.
func TestSeal_RefusesWhatCannotBeLive(t *testing.T) {
	t.Parallel()
	fresh := module{name: "regtest", specs: func() []*listquery.ListSpec {
		return []*listquery.ListSpec{{Key: "regtest.fresh"}}
	}}
	seals := fakeSeals{}
	err := seal([]module{fresh}, nil, seals.seal, seals.keys)
	if err == nil || !strings.Contains(err.Error(), "regtest") || !strings.Contains(err.Error(), "new spec on each call") {
		t.Fatalf("a ListSpecs answering fresh specs: %v, want it refused", err)
	}
	if len(seals) != 0 {
		t.Fatalf("a refused ListSpecs sealed %v, want nothing", seals.keys())
	}
	one, two := &listquery.ListSpec{Key: "regtest.twin"}, &listquery.ListSpec{Key: "regtest.twin"}
	seals = fakeSeals{}
	err = seal([]module{mod("regtest", one), mod("regtest", two)}, nil, seals.seal, seals.keys)
	if err == nil || !strings.Contains(err.Error(), "regtest.twin") {
		t.Fatalf("two instances of one key: %v, want it refused", err)
	}
	stable := &listquery.ListSpec{Key: "regtest.stable"}
	web := &listquery.ListSpec{Key: "regtest.web"}
	seals = fakeSeals{}
	if err := seal([]module{mod("regtest", stable)}, []*listquery.ListSpec{web}, seals.seal, seals.keys); err != nil {
		t.Fatalf("stable specs: %v", err)
	}
	if seals["regtest.stable"] != stable || seals["regtest.web"] != web {
		t.Fatalf("after seal: %v, want both instances sealed", seals)
	}
}

// Round 5 (re-review 4, I-1): after the registry seals, the sealed set is exactly the registered one.
// A spec sealed anywhere else (an init, a handler's constructor: never registered, so outside the key
// namespace, OpenAPI and saved-view checks) refuses the binary's start, naming its key; so does a
// registered spec the seal skipped.
func TestSeal_RefusesASpecSealedOutsideTheRegistry(t *testing.T) {
	t.Parallel()
	stable := &listquery.ListSpec{Key: "regtest.stable"}
	seals := fakeSeals{"regtest.stray": {Key: "regtest.stray"}}
	err := seal([]module{mod("regtest", stable)}, nil, seals.seal, seals.keys)
	if err == nil || !strings.Contains(err.Error(), `"regtest.stray"`) || !strings.Contains(err.Error(), "sealed outside the registry") {
		t.Fatalf("a spec sealed elsewhere: %v, want it refused naming regtest.stray", err)
	}
	if strings.Contains(err.Error(), `"regtest.stable"`) {
		t.Fatalf("the refusal names the registered spec too: %v", err)
	}
	skipped := fakeSeals{}
	err = seal([]module{mod("regtest", stable)}, nil, func(*listquery.ListSpec) error { return nil }, skipped.keys)
	if err == nil || !strings.Contains(err.Error(), `"regtest.stable"`) || !strings.Contains(err.Error(), "not sealed") {
		t.Fatalf("a registered spec left unsealed: %v, want it refused naming regtest.stable", err)
	}
}

// A saved view stores a list's own filters only: never a typed text or personal datum, never a
// member id outside "page", and only an offered sort.
func TestSavedViewKeys_NeverStoreTextOrMemberIDsInTheURL(t *testing.T) {
	t.Parallel()
	if err := Seal(); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	keys, err := SavedViewKeys()
	if err != nil {
		t.Fatalf("SavedViewKeys: %v", err)
	}
	for list, k := range keys {
		for _, name := range []string{"q", "search", "phone", "name", "gstin", "email", "docket", "customer", "maker"} {
			if _, ok := k.URL[name]; ok {
				t.Errorf("%s: a view may store %q", list, name)
			}
		}
		for _, name := range k.Page {
			if _, ok := k.URL[name]; ok {
				t.Errorf("%s: page key %q is also a URL key", list, name)
			}
		}
	}
	leads := keys["crm.leads"]
	if _, ok := leads.URL["stage"]; !ok || !slices.Contains(leads.Sorts, "name:asc") {
		t.Errorf("crm.leads = %+v, want stage in the URL keys and name:asc offered", leads)
	}
}

// Every storable url value has a declared kind: typed text, phone numbers and person ids have no
// key to sit under, and a closed-set or formatted key refuses anything else.
func TestSavedViewKeys_URLValuesByKind(t *testing.T) {
	t.Parallel()
	if err := Seal(); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	keys, err := SavedViewKeys()
	if err != nil {
		t.Fatalf("SavedViewKeys: %v", err)
	}
	const id = "0190a000-0000-7000-8000-0000000000a1"
	const typed = "Ravi 9876543210"
	// free facets and record ids are no url key at all
	for list, names := range map[string][]string{
		"crm.leads":                    {"city", "district", "product_range", "dosage_form", "phone", "owner"},
		"identity.activity":            {"record_id", "actor"},
		"inventory.products":           {"category", "manufacturer", "dosage_form", "search"},
		"dispatch.consignment_notes":   {"carrier", "failure_reason", "docket"},
		"platform.marketplace_leads":   {"state", "district", "city", "product_ranges", "dosage_forms", "q"},
		"platform.unverified_contacts": {"state_geo", "city", "q"},
	} {
		if len(keys[list].URL) == 0 {
			t.Errorf("%s: no url key", list)
		}
		for _, name := range names {
			if _, ok := keys[list].URL[name]; ok {
				t.Errorf("%s: a view may store %q", list, name)
			}
		}
	}
	for _, c := range []struct {
		list, key      string
		accept, refuse []string
	}{
		{"crm.leads", "stage", []string{"new", "lost"}, []string{"bogus", "", typed, id}},
		{"crm.leads", "state", []string{"07", "27"}, []string{"Delhi", "00", typed}},
		{"crm.leads", "pincode", []string{"110001"}, []string{"9876543210", "011001", typed}},
		{"crm.leads", "created_from", []string{"2026-12-19"}, []string{"19-12-2026", "9876543210"}},
		{"crm.leads", "has_phone", []string{"true", "false"}, []string{"yes", "9876543210"}},
		{"orders.receipts", "customer_lead_id", []string{id}, []string{"Ravi", "0190A000-0000-7000-8000-0000000000A1"}},
		{"inventory.products", "hsn", []string{"3004", "01"}, []string{"9876543210", "30a4"}},
		{"inventory.products", "expiring_within_days", []string{"0", "90"}, []string{"-1", "030", "9876543210"}},
		{"platform.marketplace_leads", "price_max", []string{"500000"}, []string{"9876543210", "1.5"}},
		{"tasks.work_items", "due_before", []string{"2026-12-19T10:00:00Z", "2026-12-19T10:00:00+05:30"}, []string{"2026-12-19", typed}},
	} {
		kind, ok := keys[c.list].URL[c.key]
		if !ok {
			t.Errorf("%s: %q is not storable", c.list, c.key)
			continue
		}
		for _, v := range c.accept {
			if !kind.Accepts(v) {
				t.Errorf("%s %s: refused %q", c.list, c.key, v)
			}
		}
		for _, v := range c.refuse {
			if kind.Accepts(v) {
				t.Errorf("%s %s: accepted %q", c.list, c.key, v)
			}
		}
	}
}

// A declaration that would let typed text or page state into the URL, or names no kind, is refused.
func TestSpecProblems_URLValues(t *testing.T) {
	t.Parallel()
	for key, spec := range map[string]*listquery.ListSpec{
		"city":  {URLValues: map[string]listquery.Param{"city": listquery.Date()}},
		"q":     {Filters: []string{"q"}, URLValues: map[string]listquery.Param{"q": listquery.ID()}},
		"owner": {Filters: []string{"owner"}, PageKeys: []string{"owner"}, URLValues: map[string]listquery.Param{"owner": listquery.ID()}},
		"stage": {Filters: []string{"stage"}, URLValues: map[string]listquery.Param{"stage": {}}},
		"type":  {Filters: []string{"type"}, URLValues: map[string]listquery.Param{"type": listquery.Enum()}},
	} {
		spec.Key = "regtest.values"
		got := specProblems("", spec)
		if len(got) != 1 || !strings.Contains(got[0], `url key "`+key+`"`) {
			t.Errorf("%s: %v, want one problem naming the url key", key, got)
		}
	}
}
