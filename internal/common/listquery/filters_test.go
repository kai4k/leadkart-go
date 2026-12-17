package listquery_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
)

// filtering is a registered spec declaring every filter key these tests read.
var filtering = registered(listquery.ListSpec{Filters: []string{
	"stage", "pincode", "due_from", "due_to", "amount_min", "amount_max", "has_gst",
	"owner", "team", "assignee", "requester", "seller", "q", "phone",
}})

func stage(v string) bool { return slices.Contains([]string{"new", "contacted", "won", "lost"}, v) }

func TestMulti(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		q    string
		want []string
	}{
		{"absent is off", "", nil},
		{"only blanks is off", "stage=&stage=%20", nil},
		{"one value", "stage=new", []string{"new"}},
		{"repeated values in order", "stage=won&stage=new", []string{"won", "new"}},
		{"blanks dropped, values trimmed", "stage=&stage=%20new%20&stage=lost", []string{"new", "lost"}},
		{"duplicates folded", "stage=new&stage=lost&stage=new", []string{"new", "lost"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			q, _ := url.ParseQuery(tc.q)
			got, err := filtering.Multi(q, "stage", stage)
			if err != nil || !slices.Equal(got, tc.want) || (tc.want == nil) != (got == nil) {
				t.Fatalf("Multi(%s) = %#v, %v; want %#v", tc.q, got, err, tc.want)
			}
		})
	}
	t.Run("26 distinct values", func(t *testing.T) {
		t.Parallel()
		q := url.Values{}
		for i := range listquery.MaxValues + 1 {
			q.Add("pincode", fmt.Sprintf("1100%02d", i))
		}
		_, err := filtering.Multi(q, "pincode", func(string) bool { return true })
		wantCode(t, err, listquery.CodeTooManyValues, "")
		q.Del("pincode")
		for i := range listquery.MaxValues {
			q.Add("pincode", fmt.Sprintf("1100%02d", i))
			q.Add("pincode", fmt.Sprintf("1100%02d", i)) // duplicates fold before the count
		}
		if got, err := filtering.Multi(q, "pincode", func(string) bool { return true }); err != nil || len(got) != listquery.MaxValues {
			t.Fatalf("25 distinct values: %d, %v", len(got), err)
		}
	})
	t.Run("an invalid value names the key", func(t *testing.T) {
		t.Parallel()
		q, _ := url.ParseQuery("stage=new&stage=bogus")
		_, err := filtering.Multi(q, "stage", stage)
		wantCode(t, err, listquery.CodeInvalidFilter, "")
		if !strings.Contains(err.Error(), "stage") {
			t.Fatalf("detail %q does not name the key", err.Error())
		}
	})
}

func day(s string) time.Time {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return d
}

func TestParseDateRange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, q  string
		from, to string
	}{
		{"absent", "", "", ""},
		{"from only", "due_from=2026-02-01", "2026-02-01", ""},
		{"to only", "due_to=2026-02-28", "", "2026-02-28"},
		{"both", "due_from=2026-02-01&due_to=2026-02-28", "2026-02-01", "2026-02-28"},
		{"one day", "due_from=2026-02-01&due_to=2026-02-01", "2026-02-01", "2026-02-01"},
		{"blank is off", "due_from=&due_to=%20", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			q, _ := url.ParseQuery(tc.q)
			got, err := filtering.ParseDateRange(q, "due")
			if err != nil {
				t.Fatalf("ParseDateRange(%s): %v", tc.q, err)
			}
			check := func(what string, p *time.Time, want string) {
				switch {
				case want == "" && p != nil:
					t.Fatalf("%s = %v, want none", what, *p)
				case want != "" && (p == nil || !p.Equal(day(want)) || p.Location() != time.UTC):
					t.Fatalf("%s = %v, want %s UTC midnight", what, p, want)
				}
			}
			check("From", got.From, tc.from)
			check("To", got.To, tc.to)
		})
	}
	for q, code := range map[string]string{
		"due_from=2026-02-30":                       "invalid_due_from",
		"due_from=2026-2-3":                         "invalid_due_from",
		"due_from=2026-02-01T00:00:00Z":             "invalid_due_from",
		"due_to=yesterday":                          "invalid_due_to",
		"due_from=2026-02-01&due_from=2026-02-02":   "invalid_due_from",
		"due_from=2026-02-02&due_to=2026-02-01":     "invalid_due_range",
		"due_from=2026-03-01&due_to=2026-02-28":     "invalid_due_range",
		"created_from=2026-01-01&due_to=2025-01-01": "",
	} {
		t.Run(q, func(t *testing.T) {
			t.Parallel()
			v, _ := url.ParseQuery(q)
			_, err := filtering.ParseDateRange(v, "due")
			if code == "" {
				if err != nil {
					t.Fatalf("another field's key is not this range's: %v", err)
				}
				return
			}
			wantCode(t, err, code, "")
		})
	}
}

func TestParseAmountRange(t *testing.T) {
	t.Parallel()
	q, _ := url.ParseQuery("amount_min=0&amount_max=150000")
	got, err := filtering.ParseAmountRange(q, "amount")
	if err != nil || got.Min == nil || *got.Min != 0 || got.Max == nil || *got.Max != 150000 {
		t.Fatalf("both: %+v, %v", got, err)
	}
	q, _ = url.ParseQuery("amount_max=5")
	if got, err := filtering.ParseAmountRange(q, "amount"); err != nil || got.Min != nil || *got.Max != 5 {
		t.Fatalf("max only: %+v, %v", got, err)
	}
	if got, err := filtering.ParseAmountRange(url.Values{}, "amount"); err != nil || got.Min != nil || got.Max != nil {
		t.Fatalf("absent: %+v, %v", got, err)
	}
	q, _ = url.ParseQuery("amount_min=500&amount_max=500")
	if _, err := filtering.ParseAmountRange(q, "amount"); err != nil {
		t.Fatalf("min equal to max: %v", err)
	}
	for raw, code := range map[string]string{
		"amount_min=-1":                     "invalid_amount_min",
		"amount_max=-100":                   "invalid_amount_max",
		"amount_max=12.50":                  "invalid_amount_max",
		"amount_min=1e3":                    "invalid_amount_min",
		"amount_min=abc":                    "invalid_amount_min",
		"amount_max=99999999999999999999":   "invalid_amount_max",
		"amount_min=1&amount_min=2":         "invalid_amount_min",
		"amount_min=500&amount_max=499":     "invalid_amount_range",
		"amount_min=%2B5":                   "invalid_amount_min",
		"outstanding_min=5&amount_max=4":    "",
		"amount_min=%205%20&amount_max=%20": "",
	} {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			v, _ := url.ParseQuery(raw)
			_, err := filtering.ParseAmountRange(v, "amount")
			if code == "" {
				if err != nil {
					t.Fatalf("want no error: %v", err)
				}
				return
			}
			wantCode(t, err, code, "")
		})
	}
}

func TestFlag(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]bool{"": false, "has_gst=": false, "has_gst=false": false, "has_gst=true": true} {
		q, _ := url.ParseQuery(raw)
		if got, err := filtering.Flag(q, "has_gst"); err != nil || got != want {
			t.Fatalf("Flag(%s) = %v, %v; want %v", raw, got, err, want)
		}
	}
	for _, raw := range []string{"has_gst=yes", "has_gst=1", "has_gst=TRUE", "has_gst=true&has_gst=false"} {
		q, _ := url.ParseQuery(raw)
		_, err := filtering.Flag(q, "has_gst")
		wantCode(t, err, listquery.CodeInvalidFilter, "")
	}
}

const (
	ownerA = "019234ab-cd56-7890-abcd-ef0123456789"
	ownerB = "019234ab-cd56-7890-abcd-ef01234567aa"
)

func TestOwners(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, q    string
		owners     []string
		team       string
		unassigned bool
	}{
		{"absent", "", nil, "", false},
		{"repeated owners canonicalised", "owner=" + strings.ToUpper(ownerA) + "&owner=%20" + ownerB + "&owner=" + ownerA + "&owner=", []string{ownerA, ownerB}, "", false},
		{"team one value", "team=" + strings.ToUpper(ownerB), nil, ownerB, false},
		{"owners and team", "owner=" + ownerA + "&team=" + ownerB, []string{ownerA}, ownerB, false},
		{"none alone is the pool", "owner=none", nil, "", true},
		{"none repeated is still the pool", "owner=none&owner=none", nil, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			q, _ := url.ParseQuery(tc.q)
			got, err := filtering.Owners(q)
			if err != nil || !slices.Equal(got.Owners, tc.owners) || got.Team != tc.team || got.Unassigned != tc.unassigned {
				t.Fatalf("Owners(%s) = %+v, %v", tc.q, got, err)
			}
		})
	}
	tooMany := url.Values{}
	for i := range listquery.MaxValues + 1 {
		tooMany.Add("owner", fmt.Sprintf("019234ab-cd56-7890-abcd-%012d", i))
	}
	_, err := filtering.Owners(tooMany)
	wantCode(t, err, listquery.CodeTooManyValues, "")
	for _, raw := range []string{
		"owner=none&owner=" + ownerA,
		"owner=none&team=" + ownerB,
		"owner=not-a-uuid",
		"owner={" + ownerA + "}",
		"owner=urn:uuid:" + ownerA,
		"owner=" + strings.ReplaceAll(ownerA, "-", ""),
		"team=" + ownerA + "&team=" + ownerB,
		"team=none",
		"team=bogus",
	} {
		q, _ := url.ParseQuery(raw)
		_, err := filtering.Owners(q)
		wantCode(t, err, listquery.CodeInvalidFilter, "")
	}
}

// Review M-7: every member filter (assignee, requester, seller, ...) reads canonical membership ids
// through one parser, as owner does.
func TestMembers(t *testing.T) {
	t.Parallel()
	q, _ := url.ParseQuery("assignee=" + strings.ToUpper(ownerA) + "&assignee=%20" + ownerB + "&assignee=" + ownerA + "&assignee=")
	got, err := filtering.Members(q, "assignee")
	if err != nil || !slices.Equal(got, []string{ownerA, ownerB}) {
		t.Fatalf("Members = %v, %v; want [A B] canonical, once each", got, err)
	}
	if got, err := filtering.Members(url.Values{}, "assignee"); err != nil || got != nil {
		t.Fatalf("absent: %v, %v; want nil", got, err)
	}
	q, _ = url.ParseQuery("requester=none")
	_, err = filtering.Members(q, "requester")
	wantCode(t, err, listquery.CodeInvalidFilter, "")
	if !strings.Contains(err.Error(), "requester") {
		t.Fatalf("detail %q does not name the key", err.Error())
	}
	tooMany := url.Values{}
	for i := range listquery.MaxValues + 1 {
		tooMany.Add("seller", fmt.Sprintf("019234ab-cd56-7890-abcd-%012d", i))
	}
	_, err = filtering.Members(tooMany, "seller")
	wantCode(t, err, listquery.CodeTooManyValues, "")
}

// Round 4: a parser reads only a filter its spec declares. Asked for any other key, the handler is out
// of step with its spec (and so its OpenAPI operation): a programming error, never the client's. Under
// tests every parser panics naming the key, whether the query carries it or not, so the handler's
// first test fails; in production it is ErrUndeclaredFilter, a 500 (TestFilters_InProductionAnUndeclaredKeyIsAnError).
// A range needs both of its keys, Owners both owner and team.
func TestFilters_AnUndeclaredKeyIsAProgrammingError(t *testing.T) {
	t.Parallel()
	spec := registered(listquery.ListSpec{Filters: []string{"stage", "due_from", "owner"}})
	anyValue := func(string) bool { return true }
	for _, tc := range []struct {
		name, key string
		parse     func(url.Values) error
	}{
		{"Multi", "city", func(q url.Values) error { _, err := spec.Multi(q, "city", anyValue); return err }},
		{"Members", "seller", func(q url.Values) error { _, err := spec.Members(q, "seller"); return err }},
		{"Flag", "has_gst", func(q url.Values) error { _, err := spec.Flag(q, "has_gst"); return err }},
		{"ParseDateRange, to undeclared", "due_to", func(q url.Values) error { _, err := spec.ParseDateRange(q, "due"); return err }},
		{"ParseDateRange", "created_from", func(q url.Values) error { _, err := spec.ParseDateRange(q, "created"); return err }},
		{"ParseAmountRange", "amount_min", func(q url.Values) error { _, err := spec.ParseAmountRange(q, "amount"); return err }},
		{"Owners, team undeclared", "team", func(q url.Values) error { _, err := spec.Owners(q); return err }},
		{"PrefixQuery", "q", func(q url.Values) error { _, err := spec.PrefixQuery(q, "q", 2, 10); return err }},
		{"PhoneQuery", "phone", func(q url.Values) error { _, err := spec.PhoneQuery(q, "phone"); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, q := range []url.Values{{}, {tc.key: {"x"}}} {
				got := panicOf(func() { _ = tc.parse(q) })
				if !strings.Contains(got, listquery.ErrUndeclaredFilter.Error()) || !strings.Contains(got, `"`+tc.key+`"`) {
					t.Errorf("query %v: panicked %q, want ErrUndeclaredFilter naming %q", q, got, tc.key)
				}
			}
		})
	}
	if got, err := spec.Multi(url.Values{"stage": {"new"}}, "stage", stage); err != nil || !slices.Equal(got, []string{"new"}) {
		t.Fatalf("a declared filter: %v, %v", got, err)
	}
}

// Round 4: every parser that reads a list query is reachable only through a spec. No exported
// function of the package (a method aside) takes the query, so a handler cannot parse a filter
// without the registered *ListSpec, as it cannot parse a sort.
func TestFilters_OnlyASpecReadsTheQuery(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	methods := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || !fn.Name.IsExported() || !takesQuery(fn) {
				continue
			}
			if fn.Recv == nil {
				t.Errorf("%s: exported func %s reads a list query without a spec: make it a *ListSpec method", e.Name(), fn.Name.Name)
				continue
			}
			methods++
		}
	}
	if methods < 10 { // ParseSortQuery, ParseSortQueryFor and the eight filter and search parsers
		t.Fatalf("%d spec methods read a query, want at least 10", methods)
	}
}

func takesQuery(fn *ast.FuncDecl) bool {
	for _, p := range fn.Type.Params.List {
		if sel, ok := p.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "Values" {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "url" {
				return true
			}
		}
	}
	return false
}

// panicOf runs f and answers what it panicked with ("" for no panic).
func panicOf(f func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = fmt.Sprint(r)
		}
	}()
	f()
	return ""
}
