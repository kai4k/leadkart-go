package ports_test

import (
	"encoding/json"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/home/ports"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The widgets are the query's read models sent as they are (a deliberate exception to "ports own
// the DTO", see internal/home/app/query/widgets.go). This test is what makes that safe (review
// RG1-M7): every JSON key the Go answer can carry is exactly a key api/openapi.yaml's HomeSummary
// documents, and the other way round, so renaming a field's tag in app/ (or a key in the spec)
// fails here instead of silently changing the web's contract.
func TestSummaryDto_JSONKeys_AreExactlyTheOpenAPISchema(t *testing.T) {
	t.Parallel()
	var full ports.SummaryDto
	fill(reflect.ValueOf(&full).Elem())
	raw, err := json.Marshal(full)
	require.NoError(t, err)
	var answer any
	require.NoError(t, json.Unmarshal(raw, &answer))
	got := keyPaths("", answer, nil)

	spec := loadSpec(t)
	want := schemaPaths(t, spec, "", lookup(t, spec, "components", "schemas", "HomeSummary"), nil)

	slices.Sort(got)
	slices.Sort(want)
	require.Equal(t, want, got, "the Home answer's JSON keys and HomeSummary in api/openapi.yaml must be the same set")
}

// Review FG-M6: the web builds from the spec, so it must say which widgets the caller's orders lead
// scope covers (every orders- and dispatch-fed one) and which it does not.
func TestHomeSpec_SaysWhichWidgetsAreLeadScoped(t *testing.T) {
	t.Parallel()
	spec := loadSpec(t)
	summary := lookup(t, spec, "components", "schemas", "HomeSummary", "properties")
	describes := func(node map[string]any, want ...string) {
		t.Helper()
		desc, _ := node["description"].(string)
		for _, w := range want {
			require.Contains(t, desc, w)
		}
	}
	describes(lookup(t, summary, "scope"), "orders- and dispatch-fed widget", "not lead-scoped")
	widgets := lookup(t, summary, "widgets", "properties")
	describes(lookup(t, widgets, "on_the_road"), "orders lead scope")
	describes(lookup(t, widgets, "campus"), "dispatch station", "orders lead scope")
	describes(lookup(t, widgets, "today"), "parcels_need_note", "late_deliveries", "orders lead scope")
	approvals := lookup(t, widgets, "approvals")
	describes(approvals, "count_capped")
	require.Contains(t, lookup(t, approvals, "properties"), "count_capped", "review FG-I1")
}

// Review RR2-M4: the web's Home fits its list cards at HomeListRows rows and reads that number from
// the spec, so every Home list states it as its `items` `maxItems`. A change of HomeListRows that
// forgets the spec fails here; one that updates it fails the web's contract test until the web
// re-plans its Home.
func TestHomeSpec_EveryListCard_StatesHomeListRowsAsMaxItems(t *testing.T) {
	t.Parallel()
	widgets := lookup(t, loadSpec(t), "components", "schemas", "HomeSummary", "properties", "widgets", "properties")
	lists := []string{
		"approvals", "recent_activity", "on_the_road", "stock_alerts",
		"follow_ups", "my_orders", "invoices_to_raise", "payment_reminders",
	}
	for _, name := range lists {
		items := lookup(t, widgets, name, "properties", "items")
		require.Equal(t, query.HomeListRows, items["maxItems"], "%s.items maxItems", name)
	}
}

// fill sets every field to a non-zero value (a pointer to a filled value, a one-element slice),
// so every omitzero key appears.
func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem())
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fill(v.Field(i))
			}
		}
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0))
	case reflect.String:
		v.SetString("x")
	case reflect.Int, reflect.Int64, reflect.Int32:
		v.SetInt(1)
	case reflect.Bool:
		v.SetBool(true)
	default:
	}
}

func keyPaths(prefix string, v any, out []string) []string {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			p := join(prefix, k)
			out = append(out, p)
			out = keyPaths(p, child, out)
		}
	case []any:
		for _, child := range x {
			out = keyPaths(prefix+"[]", child, out)
		}
	}
	return out
}

func join(prefix, k string) string {
	if prefix == "" {
		return k
	}
	return prefix + "." + k
}

func loadSpec(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile("../../../api/openapi.yaml")
	require.NoError(t, err)
	var spec map[string]any
	require.NoError(t, yaml.Unmarshal(b, &spec))
	return spec
}

func lookup(t *testing.T, node any, path ...string) map[string]any {
	t.Helper()
	for _, p := range path {
		m, ok := node.(map[string]any)
		require.True(t, ok, "spec: %v is not an object at %q", path, p)
		node = m[p]
	}
	m, ok := node.(map[string]any)
	require.True(t, ok, "spec: %v is not an object", path)
	return m
}

// schemaPaths lists the property paths a schema documents, following $ref, items and anyOf.
func schemaPaths(t *testing.T, spec map[string]any, prefix string, schema map[string]any, out []string) []string {
	t.Helper()
	if ref, ok := schema["$ref"].(string); ok {
		return schemaPaths(t, spec, prefix, lookup(t, spec, strings.Split(strings.TrimPrefix(ref, "#/"), "/")...), out)
	}
	if props, ok := schema["properties"].(map[string]any); ok {
		for k, child := range props {
			p := join(prefix, k)
			out = append(out, p)
			if c, ok := child.(map[string]any); ok {
				out = schemaPaths(t, spec, p, c, out)
			}
		}
	}
	if items, ok := schema["items"].(map[string]any); ok {
		out = schemaPaths(t, spec, prefix+"[]", items, out)
	}
	// anyOf: one of the shapes; allOf: every part (a $ref extended with more properties).
	for _, combine := range []string{"anyOf", "allOf"} {
		if alts, ok := schema[combine].([]any); ok {
			for _, alt := range alts {
				if c, ok := alt.(map[string]any); ok {
					out = schemaPaths(t, spec, prefix, c, out)
				}
			}
		}
	}
	return out
}
