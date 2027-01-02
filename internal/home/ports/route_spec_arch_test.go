// route_spec_test.go — TestArch_ guard preventing drift between the home Go HTTP route table and
// api/openapi.yaml (ADR 0050: every route home mounts has its operation in the spec, and the other
// way round). Mirror of internal/imports/ports/route_spec_test.go, scoped to the URLs home owns.

package ports_test

import (
	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/stretchr/testify/assert"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// homeRouteFiles are the files that mount home's routes.
var homeRouteFiles = []string{"http.go", "completeness_http.go", "layout_http.go"}

// homeOwns is the URL space home owns (ADR 0080): /api/v1/home and its sub-tree, and the data
// completeness read (workbook importer Task 12).
func homeOwns(path string) bool {
	return strings.HasPrefix(path, "/api/v1/home") || path == "/api/v1/data-completeness"
}

// TestArch_RouteHasSpecOperation diffs the routes home mounts against the spec's operations on
// the URLs it owns: both sets are equal.
//
// Scope: production — the test scans home's route files and the project OpenAPI spec; test files
// are not in scope per ADR 0050.
func TestArch_RouteHasSpecOperation(t *testing.T) {
	t.Parallel()
	var code []string
	for _, file := range homeRouteFiles {
		code = append(code, homeCodeRoutes(t, file)...)
	}
	spec := homeSpecRoutes(t, "../../../api/openapi.yaml")
	slices.Sort(code)
	slices.Sort(spec)
	require.Equal(t, spec, code, "home's mounted routes and api/openapi.yaml's operations on the URLs home owns must be the same set (ADR 0050)")
}

func homeCodeRoutes(t *testing.T, path string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	require.NoError(t, err)
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Handle" || len(call.Args) < 1 {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		method, p, found := strings.Cut(strings.Trim(lit.Value, "\"`"), " ")
		if found && homeOwns(p) {
			out = append(out, method+" "+p)
		}
		return true
	})
	return out
}

func homeSpecRoutes(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // arch-test fixture path
	require.NoError(t, err)
	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &spec))
	verbs := []string{"get", "post", "put", "patch", "delete", "head", "options", "trace"}
	var out []string
	for p, ops := range spec.Paths {
		if !homeOwns(p) {
			continue
		}
		for verb := range ops {
			if slices.Contains(verbs, strings.ToLower(verb)) {
				out = append(out, strings.ToUpper(verb)+" "+p)
			}
		}
	}
	return out
}

// A field Go always sends is required in the contract, so a client types it as present and needs no default.
func TestArch_HomeWidgetFieldsAreRequiredInTheSpec(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	require.NoError(t, err)
	var spec map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &spec))
	schemas := spec["components"].(map[string]any)["schemas"].(map[string]any)

	var walk func(at string, typ reflect.Type, schema map[string]any)
	walk = func(at string, typ reflect.Type, schema map[string]any) {
		if ref, ok := schema["$ref"].(string); ok {
			schema = schemas[path.Base(ref)].(map[string]any)
		}
		switch typ.Kind() {
		case reflect.Pointer:
			walk(at, typ.Elem(), schema)
		case reflect.Slice:
			if items, ok := schema["items"].(map[string]any); ok {
				walk(at+"[]", typ.Elem(), items)
			}
		case reflect.Struct:
			props, _ := schema["properties"].(map[string]any)
			required, _ := schema["required"].([]any)
			for f := range typ.Fields() {
				name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
				prop, ok := props[name].(map[string]any)
				if !assert.True(t, ok, "%s.%s is not in the spec", at, name) {
					continue
				}
				if !strings.Contains(opts, "omit") {
					assert.Contains(t, required, name, "%s.%s is always sent", at, name)
				}
				walk(at+"."+name, f.Type, prop)
			}
		}
	}
	summary := schemas["HomeSummary"].(map[string]any)["properties"].(map[string]any)
	walk("widgets", reflect.TypeFor[query.Widgets](), summary["widgets"].(map[string]any))
}
