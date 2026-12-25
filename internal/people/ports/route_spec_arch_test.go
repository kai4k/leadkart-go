// route_spec_test.go — TestArch_ guard preventing drift between the
// people Go HTTP route table and api/openapi.yaml.
//
// Per ADR 0050: every /api/v1/people/* route in code MUST have a
// matching operation in api/openapi.yaml + vice versa.
//
// Mirror of internal/platform/ports/route_spec_test.go, scoped to the
// `/api/v1/people/` prefix. Each module owns its own drift gate
// per the canonical layout (PR #31 ADR 0050 §"drift gates are
// PER-MODULE since each module owns its corner of the URL space").

package ports_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const peopleCodeRoutesGlob = "http*.go"
const peopleSpecPath = "../../../api/openapi.yaml"

// peopleOwnedPrefix is the URL namespace THIS module owns. Per
// roadmap P-1: single sub-tree `/api/v1/people/`.
const peopleOwnedPrefix = "/api/v1/people/"

type peopleRouteKey struct {
	method string
	path   string
}

func (r peopleRouteKey) String() string { return r.method + " " + r.path }

// TestArch_RouteHasSpecOperation diffs code-side routes vs spec-side
// operations under /api/v1/people/* — both sets must be equal.
//
// Scope: production — the test scans people's http.go + the project
// OpenAPI spec; test files are not in scope per ADR 0050.
func TestArch_RouteHasSpecOperation(t *testing.T) {
	t.Parallel()

	files, err := filepath.Glob(peopleCodeRoutesGlob)
	if err != nil {
		t.Fatalf("list route files: %v", err)
	}
	var codeRoutes []peopleRouteKey
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		found, err := extractPeopleCodeRoutes(file)
		if err != nil {
			t.Fatalf("extract code routes: %v", err)
		}
		codeRoutes = append(codeRoutes, found...)
	}
	specRoutes, err := extractPeopleSpecRoutes(peopleSpecPath)
	if err != nil {
		t.Fatalf("extract spec routes: %v", err)
	}

	codeSet := make(map[peopleRouteKey]struct{}, len(codeRoutes))
	for _, r := range codeRoutes {
		codeSet[r] = struct{}{}
	}
	specSet := make(map[peopleRouteKey]struct{}, len(specRoutes))
	for _, r := range specRoutes {
		specSet[r] = struct{}{}
	}

	var codeOrphans, specOrphans []peopleRouteKey
	for r := range codeSet {
		if _, ok := specSet[r]; !ok {
			codeOrphans = append(codeOrphans, r)
		}
	}
	for r := range specSet {
		if _, ok := codeSet[r]; !ok {
			specOrphans = append(specOrphans, r)
		}
	}
	slices.SortFunc(codeOrphans, func(a, b peopleRouteKey) int { return strings.Compare(a.String(), b.String()) })
	slices.SortFunc(specOrphans, func(a, b peopleRouteKey) int { return strings.Compare(a.String(), b.String()) })

	if len(codeOrphans) == 0 && len(specOrphans) == 0 {
		return
	}
	t.Logf("OpenAPI ↔ People code-route drift detected (per ADR 0050).")
	t.Logf("Total: %d code routes, %d spec operations under %s",
		len(codeSet), len(specSet), peopleOwnedPrefix)
	for _, r := range codeOrphans {
		t.Errorf("  CODE→ %s — add to api/openapi.yaml or remove the mux.Handle", r)
	}
	for _, r := range specOrphans {
		t.Errorf("  SPEC→ %s — wire in ports.AddRoutes or remove the spec entry", r)
	}
}

func extractPeopleCodeRoutes(path string) ([]peopleRouteKey, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []peopleRouteKey
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel == nil || sel.Sel.Name != "Handle" || len(call.Args) < 1 {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		raw := strings.Trim(lit.Value, "\"`")
		method, p, found := strings.Cut(raw, " ")
		if !found {
			return true
		}
		if !strings.HasPrefix(p, peopleOwnedPrefix) {
			return true
		}
		out = append(out, peopleRouteKey{method: method, path: p})
		return true
	})
	return out, nil
}

func extractPeopleSpecRoutes(path string) ([]peopleRouteKey, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(absPath) //nolint:gosec // arch-test fixture path
	if err != nil {
		return nil, err
	}
	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		return nil, err
	}
	verbs := map[string]struct{}{
		"get": {}, "post": {}, "put": {}, "patch": {}, "delete": {},
		"head": {}, "options": {}, "trace": {},
	}
	var out []peopleRouteKey
	for specPath, ops := range spec.Paths {
		if !strings.HasPrefix(specPath, peopleOwnedPrefix) {
			continue
		}
		for verb := range ops {
			if _, ok := verbs[strings.ToLower(verb)]; !ok {
				continue
			}
			out = append(out, peopleRouteKey{
				method: strings.ToUpper(verb),
				path:   specPath,
			})
		}
	}
	return out, nil
}
