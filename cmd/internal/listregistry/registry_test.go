package listregistry

import (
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

func mod(name string, specs ...listquery.ListSpec) module {
	return module{name: name, specs: func() []listquery.ListSpec { return specs }}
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
	if got := PageKeys()["targets.targets"]; !slices.Equal(got, []string{"team"}) {
		t.Errorf("PageKeys()[targets.targets] = %v, want [team]", got)
	}

	// The fixtures prove each refusal.
	leads := listquery.ListSpec{Key: "crm.leads", Route: "GET /api/v1/crm/leads", Sorts: offered("created:desc", "name:asc"), PageKeys: []string{"owner", "team"}}
	for _, tc := range []struct {
		name    string
		mods    []module
		webOnly []listquery.ListSpec
		want    []string // a substring of each problem, in order
	}{
		{"a clean registry", []module{mod("crm", leads)}, []listquery.ListSpec{{Key: "targets.targets", PageKeys: []string{"team"}}}, nil},
		{"a repeated key", []module{mod("crm", leads), mod("crm", leads)}, nil, []string{"crm.leads: registered twice"}},
		{"a web-only key repeating a module's", []module{mod("crm", leads)}, []listquery.ListSpec{{Key: "crm.leads"}}, []string{"crm.leads: registered twice"}},
		{"a malformed key", []module{mod("crm", listquery.ListSpec{Key: "crm.Leads", Sorts: offered("created:desc")})}, nil, []string{`"crm.Leads" is not <module>.<list>`}},
		{"an empty key", []module{mod("crm", listquery.ListSpec{Sorts: offered("created:desc")})}, nil, []string{`"" is not <module>.<list>`}},
		{"another module's namespace", []module{mod("orders", leads)}, nil, []string{"crm.leads: registered by orders"}},
		{"a page key outside the closed set", []module{mod("crm", listquery.ListSpec{Key: "crm.leads", Sorts: offered("created:desc"), PageKeys: []string{"owner", "phone"}})}, nil, []string{`crm.leads: page key "phone"`}},
		{"a repeated sort", []module{mod("crm", listquery.ListSpec{Key: "crm.leads", Sorts: offered("created:desc", "created:desc")})}, nil, []string{"crm.leads: sort created:desc offered twice"}},
		{"a routed list with no sort", []module{mod("crm", listquery.ListSpec{Key: "crm.leads", Route: "GET /api/v1/crm/leads"})}, nil, []string{"crm.leads: a routed list offers at least one sort"}},
		{"a view sort the list does not offer", []module{mod("crm", listquery.ListSpec{Key: "crm.leads", Sorts: offered("created:desc"), ViewSorts: map[string][]string{"handover": {"name:asc"}}})}, nil, []string{`crm.leads: view "handover" offers name:asc`}},
		{"a view that offers nothing", []module{mod("crm", listquery.ListSpec{Key: "crm.leads", Sorts: offered("created:desc"), ViewSorts: map[string][]string{"handover": nil}})}, nil, []string{`crm.leads: view "handover" offers no sort`}},
		{"a web-only list with a route", nil, []listquery.ListSpec{{Key: "targets.targets", Route: "GET /api/v1/sales-targets"}}, []string{"targets.targets: a web-only list has no route"}},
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
	report := listquery.ListSpec{Key: "reports.sales-by-rep", Route: "GET /api/v1/reports/sales-by-rep", Sorts: offered("amount:desc"), PageKeys: []string{"owner", "team"}}
	mods := []module{mod("orders", report)}
	if got := problems(mods, nil); len(got) != 0 {
		t.Fatalf("a well-formed report: %q", got)
	}
	if got := pageKeys(mods, nil)["reports.sales-by-rep"]; !slices.Equal(got, []string{"owner", "team"}) {
		t.Fatalf("pageKeys[reports.sales-by-rep] = %v", got)
	}
	if got := all(mods, nil); len(got) != 1 || got[0].Key != report.Key {
		t.Fatalf("all = %v", got)
	}
	for _, bad := range []string{"reports.sales_by_rep", "reports.Sales-by-rep", "reports.sales--by-rep", "reports."} {
		r := report
		r.Key = bad
		got := problems([]module{mod("orders", r)}, nil)
		if len(got) != 1 || !strings.Contains(got[0], "is not <module>.<list>") {
			t.Errorf("report key %q: problems %q, want it refused as malformed", bad, got)
		}
	}
}
