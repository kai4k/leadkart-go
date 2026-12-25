package adapters_test

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/ports"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// forbiddenInBrowse names what a company that has not bought a lead must never read: the identity of the contact. A
// column or field whose name holds one of these may not be in the browse's rows or read models (the masked forms are
// `masked_name` and `masked_pincode`, and the lower-cased search tokens hold the place only).
var forbiddenInBrowse = []string{"contact_name", "contactname", "email", "mobile", "gst_number", "gstnumber", "pan_number", "pannumber", "street", "notes", "logged_by", "loggedby"}

func holdsForbidden(name string) bool {
	l := strings.ToLower(name)
	if l == "pincode" {
		return true
	}
	for _, f := range forbiddenInBrowse {
		if strings.Contains(l, f) {
			return true
		}
	}
	return false
}

// TestBrowse_ProjectionHoldsNoPII: no row type the browse reads into, and no read model it builds, has a field that
// could carry the real name, a number, the street, a note or the full pincode.
func TestBrowse_ProjectionHoldsNoPII(t *testing.T) {
	t.Parallel()
	types := []any{
		db.BrowseNewestRow{}, db.BrowsePriceAscRow{}, db.BrowsePriceDescRow{}, db.BrowseSlotsRow{}, db.BrowseOrderValueRow{},
		db.GetMarketplaceLeadRow{}, db.ListLeadVerificationHistoryRow{},
		query.MarketplaceLead{}, query.MarketplaceLeadDetail{}, query.VerificationCall{},
		// what the company reads about a lead it holds a purchase of: My purchases, the purchase, the allowance statement
		db.ListTenantPurchasesNewestRow{}, db.ListTenantPurchasesOldestRow{}, db.GetLeadPurchaseRow{},
		db.ListAccountEntriesNewestRow{}, db.ListAccountEntriesOldestRow{},
		query.PurchaseView{}, query.PurchaseRecord{}, query.LeadFacts{}, query.WalletEntry{}, query.WalletEntryLead{},
		// and what the API answers
		ports.MarketplaceLeadDto{}, ports.MarketplaceLeadDetailDto{}, ports.PurchaseDto{}, ports.PurchaseLeadDto{},
		ports.LeadWalletEntryDto{}, ports.WalletEntryLeadDto{},
	}
	for _, v := range types {
		rt := reflect.TypeOf(v)
		for f := range rt.Fields() {
			if holdsForbidden(f.Name) {
				t.Errorf("%s.%s could carry what a non-buyer must not read", rt.Name(), f.Name)
			}
		}
	}
}

// TestBrowse_StatementsSelectNoPII: the SQL itself names no such column, so a SELECT * or a later edit cannot slip one in.
func TestBrowse_StatementsSelectNoPII(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("sql/marketplace_browse.sql")
	if err != nil {
		t.Fatal(err)
	}
	comment := regexp.MustCompile(`(?m)--.*$`)
	stmts := strings.Split(string(src), "-- name:")[1:]
	if len(stmts) < 7 {
		t.Fatalf("found %d statements, want the five browses, the detail and the history", len(stmts))
	}
	for _, stmt := range stmts {
		name := strings.Fields(stmt)[0]
		// the one place a browse reads a number: matching it against the company's own customers (PBI-19), never selecting it
		text := strings.ReplaceAll(comment.ReplaceAllString(stmt, ""), "c.mobile_e164 = pl.mobile_e164", "")
		if regexp.MustCompile(`(?i)select\s+(\w+\.)?\*|\b\w+\.\*`).MatchString(text) {
			t.Errorf("%s selects *", name)
		}
		for _, f := range forbiddenInBrowse {
			if regexp.MustCompile(`(?i)\b\w*` + f + `\w*\b`).MatchString(text) {
				t.Errorf("%s names %q", name, f)
			}
		}
		// The full pincode may appear only as the prefix filter after FROM, never in a select list.
		sel := text
		if i := strings.Index(strings.ToLower(sel), "\nfrom "); i > 0 {
			sel = sel[:i]
		}
		if regexp.MustCompile(`(?i)\bpincode\b`).MatchString(sel) {
			t.Errorf("%s selects the full pincode", name)
		}
	}
}

// TestPurchaseReads_StatementsSelectNoPII: a company that holds a lead reads its masked name and place, never the contact's own
// details, on My purchases, one purchase and the allowance statement either. The same text rules as the browse's apply; the
// lead's pincode is not selected at all there.
func TestPurchaseReads_StatementsSelectNoPII(t *testing.T) {
	t.Parallel()
	comment := regexp.MustCompile(`(?m)--.*$`)
	star := regexp.MustCompile(`(?i)select\s+(\w+\.)?\*|\b\w+\.\*`)
	for _, c := range []struct {
		file  string
		only  string // the one statement to judge, "" for every statement of the file
		count int
	}{
		{"sql/purchases_read.sql", "", 2},
		{"sql/lead_account_entries.sql", "", 2},
		{"sql/lead_purchases.sql", "GetLeadPurchase", 1},
	} {
		src, err := os.ReadFile(c.file)
		if err != nil {
			t.Fatal(err)
		}
		judged := 0
		for _, stmt := range strings.Split(string(src), "-- name:")[1:] {
			name := strings.Fields(stmt)[0]
			if c.only != "" && name != c.only {
				continue
			}
			judged++
			text := comment.ReplaceAllString(stmt, "")
			if star.MatchString(text) {
				t.Errorf("%s selects *", name)
			}
			for _, f := range forbiddenInBrowse {
				if regexp.MustCompile(`(?i)\b\w*` + f + `\w*\b`).MatchString(text) {
					t.Errorf("%s names %q", name, f)
				}
			}
			if regexp.MustCompile(`(?i)\bpincode\b`).MatchString(text) {
				t.Errorf("%s names the full pincode", name)
			}
		}
		if judged != c.count {
			t.Errorf("%s: judged %d statements, want %d", c.file, judged, c.count)
		}
	}
}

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
