package adapters_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
)

// The reader reads ONE index per request, chosen by what the request names, and every filter that index does not serve is a residual:
// the walk's budget counts index rows only when no second filter sits in its conditions.
func TestPlanContactWalks_OneIndexPerRequestTheRestResiduals(t *testing.T) {
	t.Parallel()
	oldest := listquery.Sort{Key: query.SortContactCreatedAt, Dir: listquery.Asc}
	byCallback := listquery.Sort{Key: query.SortContactCallbackAt, Dir: listquery.Asc}
	byName := listquery.Sort{Key: query.SortContactName, Dir: listquery.Asc}
	day := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		sort     listquery.Sort
		f        query.ContactFilter
		selector string
		walks    int
		budget   int
		residual bool
	}{
		{"unfiltered", oldest, query.ContactFilter{}, "all", 1, 1000, false},
		{"a name", oldest, query.ContactFilter{QName: "anil"}, "all", 1, 1000, true},
		{"callback due", oldest, query.ContactFilter{CallbackDue: true}, "all", 1, 1000, true},
		{"a created range is the walk's own condition", oldest, query.ContactFilter{From: &day}, "all", 1, 1000, false},
		{"one state", oldest, query.ContactFilter{States: []string{"new"}}, "state", 1, 1000, false},
		{"one state and a name", oldest, query.ContactFilter{States: []string{"new"}, QName: "a"}, "state", 1, 1000, true},
		{"three states split the budget", oldest, query.ContactFilter{States: []string{"new", "busy", "verified"}}, "state", 3, 333, false},
		{"a geo state", oldest, query.ContactFilter{StateGeo: "Goa"}, "state_geo", 1, 1000, false},
		{"a geo state and a state", oldest, query.ContactFilter{StateGeo: "Goa", States: []string{"new"}}, "state_geo", 1, 1000, true},
		{"a city beats a geo state and a state", oldest, query.ContactFilter{City: "margao", StateGeo: "Goa", States: []string{"new"}}, "city", 1, 1000, true},
		{"a city alone", oldest, query.ContactFilter{City: "margao"}, "city", 1, 1000, false},
		{"a number", oldest, query.ContactFilter{QMobile: "+919000000001"}, "mobile", 1, 1000, false},
		{"a number and a state", oldest, query.ContactFilter{QMobile: "+919000000001", States: []string{"new"}}, "mobile", 1, 1000, true},
		{"the callback queue", byCallback, query.ContactFilter{}, "all", 1, 1000, false},
		{"the callback queue of the busy state is no residual", byCallback, query.ContactFilter{States: []string{"busy"}}, "all", 1, 1000, false},
		{"the callback queue of busy and another state is no residual", byCallback, query.ContactFilter{States: []string{"busy", "new"}}, "all", 1, 1000, false},
		{"the callback queue and callback due is a range of its index", byCallback, query.ContactFilter{CallbackDue: true}, "all", 1, 1000, false},
		{"the callback queue and a city", byCallback, query.ContactFilter{City: "pune"}, "all", 1, 1000, true},
		{"a name search", byName, query.ContactFilter{QName: "anil"}, "all", 1, 1000, false},
		{"a name search and callback due", byName, query.ContactFilter{QName: "anil", CallbackDue: true}, "all", 1, 1000, true},
		{"a name search and a created range", byName, query.ContactFilter{QName: "anil", To: &day}, "all", 1, 1000, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			walks, err := adapters.ContactWalks(tc.sort, tc.f)
			if err != nil {
				t.Fatal(err)
			}
			if len(walks) != tc.walks {
				t.Fatalf("%d walks, want %d: %+v", len(walks), tc.walks, walks)
			}
			total := 0
			for _, w := range walks {
				if w.Selector != tc.selector && tc.sort.Key == query.SortContactCreatedAt || w.Budget != tc.budget || w.Residual != tc.residual {
					t.Errorf("walk %+v, want selector %s budget %d residual %v", w, tc.selector, tc.budget, tc.residual)
				}
				total += w.Budget
			}
			if total > 1000 {
				t.Errorf("the walks' budgets total %d, over the request's 1,000", total)
			}
		})
	}
	for name, tc := range map[string]struct {
		sort listquery.Sort
		f    query.ContactFilter
	}{
		"a number in the callback queue": {byCallback, query.ContactFilter{QMobile: "+919000000001"}},
		"a name order without a name":    {byName, query.ContactFilter{}},
	} {
		if _, err := adapters.ContactWalks(tc.sort, tc.f); err == nil {
			t.Errorf("%s was planned, want a refusal (the view refuses it first)", name)
		}
	}
}

// The callback queue lists the busy contacts: states without busy plan no walk (the HTTP view refuses the request before it gets here).
func TestPlanContactWalks_TheCallbackQueueOfStatesWithoutBusyReadsNothing(t *testing.T) {
	t.Parallel()
	byCallback := listquery.Sort{Key: query.SortContactCallbackAt, Dir: listquery.Asc}
	walks, err := adapters.ContactWalks(byCallback, query.ContactFilter{States: []string{"new", "verified"}})
	if err != nil || len(walks) != 0 {
		t.Fatalf("walks %+v, err %v; want none", walks, err)
	}
}
