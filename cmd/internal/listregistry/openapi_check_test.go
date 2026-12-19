package listregistry

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/leadkart/leadkart-go/api"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
)

// checkAgainstOpenAPI holds every routed spec to its operation in the OpenAPI document: the operation
// exists; its `sort` query parameter's enum is the spec's sort values in order and its default the
// first; the parameter's x-view-sorts is the spec's ViewSorts; the operation's x-list-key is the key;
// every filter key is a query parameter of the operation. Each operation with an x-list-key has a
// routed spec, an operation with a `sort` query parameter has an x-list-key, and the document's
// x-web-only-lists is the web-only keys in order. A routed operation takes the one shape ADR 0089 §1
// writes down (sort schema allOf [ListSort, {enum}], 400 ListQueryRefused), and those two components
// exist exactly when an operation carries x-list-key.
func checkAgainstOpenAPI(t *testing.T, doc []byte, specs, webOnly []*listquery.ListSpec) []string {
	t.Helper()
	var root map[string]any
	if err := yaml.Unmarshal(doc, &root); err != nil {
		t.Fatalf("openapi: %v", err)
	}
	params := func() map[string]any {
		c, _ := root["components"].(map[string]any)
		p, _ := c["parameters"].(map[string]any)
		return p
	}()
	resolve := func(p any) map[string]any {
		m, _ := p.(map[string]any)
		if ref, ok := m["$ref"].(string); ok {
			m, _ = params[strings.TrimPrefix(ref, "#/components/parameters/")].(map[string]any)
		}
		return m
	}
	// queryParams are an operation's query parameters by name, its path item's included.
	queryParams := func(item, op map[string]any) map[string]map[string]any {
		query := map[string]map[string]any{}
		for _, list := range []any{item["parameters"], op["parameters"]} {
			ps, _ := list.([]any)
			for _, p := range ps {
				if m := resolve(p); m["in"] == "query" {
					name, _ := m["name"].(string)
					query[name] = m
				}
			}
		}
		return query
	}
	paths, _ := root["paths"].(map[string]any)
	var out []string
	routed := map[string]bool{}
	for _, s := range specs {
		if s.Route == "" {
			continue
		}
		routed[s.Route] = true
		method, path, _ := strings.Cut(s.Route, " ")
		item, _ := paths[path].(map[string]any)
		op, ok := item[strings.ToLower(method)].(map[string]any)
		if !ok {
			out = append(out, fmt.Sprintf("%s: no operation %s", s.Key, s.Route))
			continue
		}
		if key, _ := op["x-list-key"].(string); key != s.Key {
			out = append(out, fmt.Sprintf("%s: %s has x-list-key %q", s.Key, s.Route, key))
		}
		if ref, _ := mapAt(op, "responses", "400")["$ref"].(string); ref != listQueryRefusedRef {
			out = append(out, fmt.Sprintf("%s: %s answers 400 without $ref '%s'", s.Key, s.Route, listQueryRefusedRef))
		}
		query := queryParams(item, op)
		for _, f := range s.Filters {
			if query[f] == nil {
				out = append(out, fmt.Sprintf("%s: filter %q is not a query parameter of %s", s.Key, f, s.Route))
			}
		}
		sortParam := query["sort"]
		if sortParam == nil {
			out = append(out, fmt.Sprintf("%s: %s declares no sort parameter", s.Key, s.Route))
			continue
		}
		schema, _ := sortParam["schema"].(map[string]any)
		if enum, shaped := listSortEnum(schema); !shaped {
			out = append(out, fmt.Sprintf("%s: sort schema is not allOf [$ref '%s', {enum}], its default beside the allOf (ADR 0089 §1)", s.Key, listSortRef))
		} else if !slices.Equal(enum, sortValues(s)) {
			out = append(out, fmt.Sprintf("%s: sort enum %v, want %v", s.Key, enum, sortValues(s)))
		}
		if def, _ := schema["default"].(string); len(s.Sorts) > 0 && def != s.Sorts[0].Sort.String() {
			out = append(out, fmt.Sprintf("%s: sort default %q, want %s", s.Key, def, s.Sorts[0].Sort))
		}
		views := map[string][]string{}
		raw, _ := sortParam["x-view-sorts"].(map[string]any)
		for v, list := range raw {
			views[v] = strs(list)
		}
		if !maps.EqualFunc(views, s.ViewSorts, slices.Equal) {
			out = append(out, fmt.Sprintf("%s: x-view-sorts %v, want %v", s.Key, views, s.ViewSorts))
		}
	}
	anyKeyed := false
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		item, _ := paths[path].(map[string]any)
		for _, method := range slices.Sorted(maps.Keys(item)) {
			op, ok := item[method].(map[string]any)
			if !ok {
				continue // the path item's own parameters, summary, ...
			}
			key, keyed := op["x-list-key"].(string)
			anyKeyed = anyKeyed || keyed
			switch {
			case keyed && !routed[strings.ToUpper(method)+" "+path]:
				out = append(out, fmt.Sprintf("%s: %s %s carries x-list-key with no registered spec", key, strings.ToUpper(method), path))
			case !keyed && queryParams(item, op)["sort"] != nil:
				out = append(out, fmt.Sprintf("%s %s declares a sort parameter but no x-list-key: a list registers its spec and names its key", strings.ToUpper(method), path))
			}
		}
	}
	out = append(out, listComponentProblems(root, anyKeyed)...)
	want := make([]string, 0, len(webOnly))
	for _, s := range webOnly {
		want = append(want, s.Key)
	}
	if got := strs(root["x-web-only-lists"]); !slices.Equal(got, want) {
		out = append(out, fmt.Sprintf("x-web-only-lists %v, want %v", got, want))
	}
	return out
}

// The shared list components (ADR 0089 §1): a list's sort parameter builds on ListSort and its 400 is
// ListQueryRefused. They exist exactly when an operation carries x-list-key.
const (
	listSortRef         = "#/components/schemas/ListSort"
	listQueryRefusedRef = "#/components/responses/ListQueryRefused"
)

// listSortEnum reads the one sort schema shape a list takes, `allOf: [{$ref: ListSort}, {enum: [...]}]`
// (the default beside the allOf); shaped is false for any other shape.
func listSortEnum(schema map[string]any) (enum []string, shaped bool) {
	all, _ := schema["allOf"].([]any)
	if len(all) != 2 {
		return nil, false
	}
	base, _ := all[0].(map[string]any)
	values, _ := all[1].(map[string]any)
	if len(base) != 1 || base["$ref"] != listSortRef || values["enum"] == nil {
		return nil, false
	}
	return strs(values["enum"]), true
}

// listComponentProblems holds the shared list components to their users: present when an operation
// carries x-list-key, absent when none does (a component nobody references is not kept).
func listComponentProblems(root map[string]any, anyKeyed bool) []string {
	var out []string
	for _, ref := range []string{listQueryRefusedRef, listSortRef} {
		parts := strings.Split(strings.TrimPrefix(ref, "#/"), "/")
		_, present := mapAt(root, parts[:2]...)[parts[2]]
		name := strings.Join(parts, ".")
		switch {
		case anyKeyed && !present:
			out = append(out, fmt.Sprintf("an operation carries x-list-key but %s is absent: the first list adds it (ADR 0089 §1)", name))
		case !anyKeyed && present:
			out = append(out, name+" is referenced by no list: no operation carries x-list-key")
		}
	}
	return out
}

// mapAt walks nested YAML maps by key; nil where a step is missing.
func mapAt(m map[string]any, path ...string) map[string]any {
	for _, p := range path {
		m, _ = m[p].(map[string]any)
	}
	return m
}

func strs(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// Review Focus 4: every list's offered sorts are its OpenAPI sort enum, and the fixture proves the
// check fails on each drift.
func TestListSpecs_MatchOpenAPISortEnums(t *testing.T) {
	t.Parallel()
	if got := checkAgainstOpenAPI(t, api.OpenAPIYAML, All(), webOnly); len(got) != 0 {
		t.Fatalf("api/openapi.yaml and the list registry disagree:\n  %s", strings.Join(got, "\n  "))
	}

	doc, err := os.ReadFile("testdata/listspec_openapi.yaml")
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	items := func() *listquery.ListSpec {
		return &listquery.ListSpec{
			Key: "demo.items", Route: "GET /api/v1/demo/items",
			Sorts:     offered("created:desc", "name:asc"),
			ViewSorts: map[string][]string{"archived": {"created:desc"}},
			Filters:   []string{"stage", "created_from", "created_to"},
		}
	}
	web := []*listquery.ListSpec{{Key: "demo.web"}}
	for _, tc := range []struct {
		name    string
		edit    func(*listquery.ListSpec)
		webOnly []*listquery.ListSpec
		want    []string
	}{
		{"agrees", func(*listquery.ListSpec) {}, web, nil},
		{"a drifted enum", func(s *listquery.ListSpec) { s.Sorts = offered("created:desc", "name:desc") }, web, []string{"demo.items: sort enum [created:desc name:asc], want [created:desc name:desc]"}},
		{"a drifted default", func(s *listquery.ListSpec) { s.Sorts = offered("name:asc", "created:desc") }, web, []string{"sort enum", `sort default "created:desc", want name:asc`}},
		{"a drifted x-view-sorts", func(s *listquery.ListSpec) { s.ViewSorts = map[string][]string{"archived": {"name:asc"}} }, web, []string{"x-view-sorts"}},
		{"views the document lacks", func(s *listquery.ListSpec) { s.ViewSorts = nil }, web, []string{"x-view-sorts"}},
		{"a missing filter parameter", func(s *listquery.ListSpec) { s.Filters = append(s.Filters, "city") }, web, []string{`filter "city" is not a query parameter`}},
		{"a drifted x-list-key", func(s *listquery.ListSpec) { s.Key = "demo.things" }, web, []string{`demo.things: GET /api/v1/demo/items has x-list-key "demo.items"`}},
		{"a missing route", func(s *listquery.ListSpec) { s.Route = "GET /api/v1/demo/gone" }, web, []string{"no operation GET /api/v1/demo/gone", "carries x-list-key with no registered spec"}},
		{"drifted web-only lists", func(*listquery.ListSpec) {}, []*listquery.ListSpec{{Key: "demo.web"}, {Key: "demo.more"}}, []string{"x-web-only-lists [demo.web], want [demo.web demo.more]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := items()
			tc.edit(s)
			got := checkAgainstOpenAPI(t, doc, []*listquery.ListSpec{s}, tc.webOnly)
			if len(got) != len(tc.want) {
				t.Fatalf("findings %q, want %d matching %q", got, len(tc.want), tc.want)
			}
			for i, w := range tc.want {
				if !strings.Contains(got[i], w) {
					t.Errorf("finding %d = %q, want it to say %q", i, got[i], w)
				}
			}
		})
	}
}

// Review I-4: an operation that offers a sort but names no list key is a list outside the registry;
// its enum could drift from any spec unchecked. An operation with no sort parameter is not a list here.
func TestListSpecs_ASortParameterNeedsAListKey(t *testing.T) {
	t.Parallel()
	doc, err := os.ReadFile("testdata/listspec_openapi_orphan_sort.yaml")
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	got := checkAgainstOpenAPI(t, doc, nil, nil)
	if len(got) != 1 || !strings.Contains(got[0], "GET /api/v1/demo/orphans declares a sort parameter but no x-list-key") {
		t.Fatalf("findings %q, want one naming GET /api/v1/demo/orphans", got)
	}
}

// Review M-6: the list components exist exactly when a list uses them, and every list operation uses
// them in the one shape ADR 0089 §1 writes down. Each case edits the compliant fixture.
func TestListSpecs_ListOperationsUseTheSharedComponents(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/listspec_openapi.yaml")
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	spec := &listquery.ListSpec{
		Key: "demo.items", Route: "GET /api/v1/demo/items",
		Sorts:     offered("created:desc", "name:asc"),
		ViewSorts: map[string][]string{"archived": {"created:desc"}},
		Filters:   []string{"stage", "created_from", "created_to"},
	}
	sortSchema := func(root map[string]any) map[string]any {
		ps, _ := mapAt(root, "paths", "/api/v1/demo/items", "get")["parameters"].([]any)
		return mapAt(ps[2].(map[string]any), "schema")
	}
	for _, tc := range []struct {
		name  string
		specs []*listquery.ListSpec
		edit  func(root map[string]any)
		want  []string
	}{
		{"a compliant list", []*listquery.ListSpec{spec}, func(map[string]any) {}, nil},
		{"a 400 that is not ListQueryRefused", []*listquery.ListSpec{spec}, func(root map[string]any) {
			mapAt(root, "paths", "/api/v1/demo/items", "get", "responses")["400"] = map[string]any{"$ref": "#/components/responses/BadRequest"}
		}, []string{"demo.items: GET /api/v1/demo/items answers 400 without $ref '#/components/responses/ListQueryRefused'"}},
		{"no 400 at all", []*listquery.ListSpec{spec}, func(root map[string]any) {
			delete(mapAt(root, "paths", "/api/v1/demo/items", "get", "responses"), "400")
		}, []string{"answers 400 without $ref '#/components/responses/ListQueryRefused'"}},
		{"a bare enum, no ListSort", []*listquery.ListSpec{spec}, func(root map[string]any) {
			s := sortSchema(root)
			delete(s, "allOf")
			s["type"], s["enum"] = "string", []any{"created:desc", "name:asc"}
		}, []string{"demo.items: sort schema is not allOf [$ref '#/components/schemas/ListSort', {enum}]"}},
		{"another ref in the allOf", []*listquery.ListSpec{spec}, func(root map[string]any) {
			sortSchema(root)["allOf"].([]any)[0] = map[string]any{"$ref": "#/components/schemas/Other"}
		}, []string{"sort schema is not allOf [$ref '#/components/schemas/ListSort', {enum}]"}},
		{"a list with the components absent", []*listquery.ListSpec{spec}, func(root map[string]any) {
			delete(mapAt(root, "components", "schemas"), "ListSort")
			delete(mapAt(root, "components", "responses"), "ListQueryRefused")
		}, []string{
			"an operation carries x-list-key but components.responses.ListQueryRefused is absent",
			"an operation carries x-list-key but components.schemas.ListSort is absent",
		}},
		{"the components with no list", nil, func(root map[string]any) {
			delete(mapAt(root, "paths"), "/api/v1/demo/items")
		}, []string{
			"components.responses.ListQueryRefused is referenced by no list: no operation carries x-list-key",
			"components.schemas.ListSort is referenced by no list: no operation carries x-list-key",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var root map[string]any
			if err := yaml.Unmarshal(raw, &root); err != nil {
				t.Fatalf("fixture: %v", err)
			}
			tc.edit(root)
			doc, err := yaml.Marshal(root)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			got := checkAgainstOpenAPI(t, doc, tc.specs, []*listquery.ListSpec{{Key: "demo.web"}})
			if len(got) != len(tc.want) {
				t.Fatalf("findings %q, want %d matching %q", got, len(tc.want), tc.want)
			}
			for i, w := range tc.want {
				if !strings.Contains(got[i], w) {
					t.Errorf("finding %d = %q, want it to say %q", i, got[i], w)
				}
			}
		})
	}
}

// Where OpenAPI closes a filter to an enum, a saved view's kind for it is exactly that set (or a
// flag for "true"/"false").
func TestListSpecs_URLValuesMatchOpenAPIEnums(t *testing.T) {
	t.Parallel()
	var root map[string]any
	if err := yaml.Unmarshal(api.OpenAPIYAML, &root); err != nil {
		t.Fatalf("openapi: %v", err)
	}
	checked := 0
	for _, s := range All() {
		method, path, _ := strings.Cut(s.Route, " ")
		op := mapAt(root, "paths", path, strings.ToLower(method))
		params, _ := op["parameters"].([]any)
		for _, p := range params {
			param, _ := p.(map[string]any)
			name, _ := param["name"].(string)
			kind, stored := s.URLValues[name]
			if param["in"] != "query" || !stored {
				continue
			}
			schema := mapAt(param, "schema")
			if items := mapAt(schema, "items"); items != nil {
				schema = items
			}
			raw, _ := schema["enum"].([]any)
			enum := make([]string, len(raw))
			for i, v := range raw {
				enum[i] = fmt.Sprint(v) // a numeric enum compares by its wire form
			}
			if len(enum) == 0 {
				continue
			}
			checked++
			want := kind.Values()
			if want == nil && kind.Accepts("true") {
				want = []string{"true", "false"}
			}
			slices.Sort(enum)
			slices.Sort(want)
			if !slices.Equal(enum, want) {
				t.Errorf("%s %s: kind holds %v, OpenAPI %v", s.Key, name, want, enum)
			}
		}
	}
	if checked < 20 {
		t.Errorf("only %d enum filters compared", checked)
	}
}
