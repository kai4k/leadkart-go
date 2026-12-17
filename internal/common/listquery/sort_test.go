package listquery_test

import (
	"errors"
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
			got, err := tc.spec.ParseSort(tc.raw)
			if err != nil || got.Sort.String() != tc.want || got.Kind != tc.kind {
				t.Fatalf("ParseSort(%q) = %v %v, %v; want %s", tc.raw, got.Sort, got.Kind, err, tc.want)
			}
		})
	}
	for _, raw := range []string{"name:sideways", "nope:asc", "nope", "name:desc", "name:", ":asc", "created:desc:x", "CREATED:desc"} {
		t.Run("refuses "+raw, func(t *testing.T) {
			t.Parallel()
			_, err := leads.ParseSort(raw)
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
		got, err := spec.ParseSortFor(tc.view, tc.raw)
		if err != nil || got.Sort.String() != tc.want {
			t.Fatalf("ParseSortFor(%q, %q) = %v, %v; want %s", tc.view, tc.raw, got.Sort, err, tc.want)
		}
	}
	_, err := spec.ParseSortFor("handover", "name:asc")
	wantCode(t, err, listquery.CodeSortNotOffered, `the "handover" view offers only created:desc`)
	_, err = spec.ParseSortFor("handover", "nope:asc")
	wantCode(t, err, listquery.CodeInvalidSort, "created:desc, name:asc")
}
