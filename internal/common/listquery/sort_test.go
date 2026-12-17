package listquery_test

import (
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

var leads = listquery.ListSpec{
	Key:   "crm.leads",
	Route: "GET /api/v1/crm/leads",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "created", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "name", Dir: listquery.Asc}, Kind: pagination.ValueText},
	},
}

// wantCode asserts err is a *listquery.Error carrying code (and, when given, exactly detail).
func wantCode(t *testing.T, err error, code, detail string) {
	t.Helper()
	var le *listquery.Error
	if !errors.As(err, &le) {
		t.Fatalf("error = %v (%T), want *listquery.Error %s", err, err, code)
	}
	if le.Code != code {
		t.Fatalf("code = %q (%s), want %q", le.Code, le.Detail, code)
	}
	if detail != "" && le.Detail != detail {
		t.Fatalf("detail = %q, want %q", le.Detail, detail)
	}
	if le.Error() != le.Detail {
		t.Fatalf("Error() = %q, want the detail", le.Error())
	}
}

func TestParseSort(t *testing.T) {
	t.Parallel()
	withDesc := leads
	withDesc.Sorts = append(append([]listquery.SortOption{}, leads.Sorts...),
		listquery.SortOption{Sort: listquery.Sort{Key: "name", Dir: listquery.Desc}, Kind: pagination.ValueText})
	for _, tc := range []struct {
		name string
		spec listquery.ListSpec
		raw  string
		want string
		kind pagination.ValueKind
	}{
		{"blank is the default", leads, "", "created:desc", pagination.ValueTime},
		{"spaces are blank", leads, "  ", "created:desc", pagination.ValueTime},
		{"a key alone is its first offered direction", leads, "name", "name:asc", pagination.ValueText},
		{"key and direction", leads, "created:desc", "created:desc", pagination.ValueTime},
		{"a second direction when offered", withDesc, "name:desc", "name:desc", pagination.ValueText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := sortOf(tc.spec, tc.raw)
			if err != nil || got.Sort.String() != tc.want || got.Kind != tc.kind {
				t.Fatalf("sort=%q: %v %v, %v; want %s", tc.raw, got.Sort, got.Kind, err, tc.want)
			}
		})
	}
	for _, raw := range []string{"name:sideways", "nope:asc", "nope", "name:desc", "name:", ":asc", "created:desc:x", "CREATED:desc"} {
		t.Run("refuses "+raw, func(t *testing.T) {
			t.Parallel()
			_, err := sortOf(leads, raw)
			wantCode(t, err, listquery.CodeInvalidSort, "created:desc, name:asc")
		})
	}
	if got := (listquery.Sort{Key: "name", Dir: listquery.Asc}); got.String() != "name:asc" || got.Desc() || !(listquery.Sort{Key: "a", Dir: listquery.Desc}).Desc() {
		t.Fatalf("Sort.String / Desc: %v", got)
	}
}

func TestParseSortFor(t *testing.T) {
	t.Parallel()
	spec := leads
	spec.ViewSorts = map[string][]string{"handover": {"created:desc"}, "unassigned": {"name:asc"}}
	for _, tc := range []struct{ view, raw, want string }{
		{"", "name:asc", "name:asc"},
		{"mine", "name", "name:asc"},
		{"handover", "", "created:desc"},
		{"handover", "created:desc", "created:desc"},
		{"handover", "created", "created:desc"},
		{"unassigned", "", "name:asc"}, // a view's default is its own first sort
	} {
		got, err := sortFor(spec, tc.view, tc.raw)
		if err != nil || got.Sort.String() != tc.want {
			t.Fatalf("view %q, sort=%q: %v, %v; want %s", tc.view, tc.raw, got.Sort, err, tc.want)
		}
	}
	_, err := sortFor(spec, "handover", "name:asc")
	wantCode(t, err, listquery.CodeSortNotOffered, `the "handover" view offers only created:desc`)
	_, err = sortFor(spec, "handover", "nope:asc")
	wantCode(t, err, listquery.CodeInvalidSort, "created:desc, name:asc")
}

// Review M-2: in a view that narrows a key to one direction, the key alone is the view's direction,
// not the list's first; an offered key the view does not offer at all stays sort_not_offered.
func TestParseSortFor_ABareKeyTakesTheViewsDirection(t *testing.T) {
	t.Parallel()
	spec := listquery.ListSpec{
		Sorts: []listquery.SortOption{
			{Sort: listquery.Sort{Key: "created", Dir: listquery.Desc}},
			{Sort: listquery.Sort{Key: "name", Dir: listquery.Asc}},
			{Sort: listquery.Sort{Key: "name", Dir: listquery.Desc}},
		},
		ViewSorts: map[string][]string{"archived": {"name:desc"}},
	}
	if got, err := sortFor(spec, "archived", "name"); err != nil || got.Sort.String() != "name:desc" {
		t.Fatalf("bare key in the view: %v, %v; want name:desc", got.Sort, err)
	}
	if got, err := sortFor(spec, "", "name"); err != nil || got.Sort.String() != "name:asc" {
		t.Fatalf("bare key outside the view: %v, %v; want the list's first, name:asc", got.Sort, err)
	}
	_, err := sortFor(spec, "archived", "created")
	wantCode(t, err, listquery.CodeSortNotOffered, `the "archived" view offers only name:desc`)
	_, err = sortFor(spec, "archived", "nope")
	wantCode(t, err, listquery.CodeInvalidSort, "created:desc, name:asc, name:desc")
}

// Review M-1: a list reads its sort from the query once; a repeated `sort` is refused like a repeated
// range or flag, never silently the first value.
func TestParseSortQuery(t *testing.T) {
	t.Parallel()
	viewed := leads
	viewed.ViewSorts = map[string][]string{"handover": {"created:desc"}}
	spec := registered(viewed)
	for raw, want := range map[string]string{"": "created:desc", "sort=name": "name:asc", "sort=created:desc": "created:desc"} {
		q, _ := url.ParseQuery(raw)
		if got, err := spec.ParseSortQuery(q); err != nil || got.Sort.String() != want {
			t.Errorf("ParseSortQuery(%s) = %v, %v; want %s", raw, got.Sort, err, want)
		}
	}
	for _, raw := range []string{"sort=name:asc&sort=created:desc", "sort=name:asc&sort=name:asc", "sort=&sort="} {
		q, _ := url.ParseQuery(raw)
		_, err := spec.ParseSortQuery(q)
		wantCode(t, err, listquery.CodeInvalidSort, "created:desc, name:asc")
		_, err = spec.ParseSortQueryFor("handover", q)
		wantCode(t, err, listquery.CodeInvalidSort, "created:desc, name:asc")
	}
	q, _ := url.ParseQuery("sort=name:asc")
	_, err := spec.ParseSortQueryFor("handover", q)
	wantCode(t, err, listquery.CodeSortNotOffered, "")
	if got, err := spec.ParseSortQueryFor("handover", url.Values{}); err != nil || got.Sort.String() != "created:desc" {
		t.Fatalf("ParseSortQueryFor default: %v, %v", got.Sort, err)
	}
}

// Re-review N-3: a handler reads the sort from its query, so a repeated `sort` is always refused; the
// raw-string parse is not an entry point.
func TestListSpec_TheQueryFormsAreTheOnlySortEntry(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[*listquery.ListSpec]()
	for _, raw := range []string{"ParseSort", "ParseSortFor"} {
		if _, ok := typ.MethodByName(raw); ok {
			t.Errorf("ListSpec exports %s: read the sort with ParseSortQuery / ParseSortQueryFor", raw)
		}
	}
	for _, query := range []string{"ParseSortQuery", "ParseSortQueryFor"} {
		if _, ok := typ.MethodByName(query); !ok {
			t.Errorf("ListSpec does not export %s", query)
		}
	}
}

// sortOf and sortFor read a raw sort value as a handler does: through the list's registered spec and its
// query, `sort` once.
func sortOf(s listquery.ListSpec, raw string) (listquery.SortOption, error) {
	return registered(s).ParseSortQuery(url.Values{"sort": {raw}})
}

func sortFor(s listquery.ListSpec, view, raw string) (listquery.SortOption, error) {
	return registered(s).ParseSortQueryFor(view, url.Values{"sort": {raw}})
}

// specSeq keeps the keys registered seals unique: the seal is process-wide, one instance per key.
var specSeq atomic.Int64

// registered seals a copy of s under a key no other test seals, as the registry seals a module's spec
// at startup: only a sealed spec parses.
func registered(s listquery.ListSpec) *listquery.ListSpec {
	s.Key = fmt.Sprintf("listquery.test_%d", specSeq.Add(1))
	if err := listquery.Seal(&s); err != nil {
		panic(err)
	}
	return &s
}
