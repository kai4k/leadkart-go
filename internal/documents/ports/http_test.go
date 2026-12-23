package ports_test

import (
	"context"
	"github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/ports"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"go/ast"
	"go/parser"
	"go/token"
	"gopkg.in/yaml.v3"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// route_registration_test.go — TestArch_ guard against Go 1.22+ ServeMux
// pattern-conflict panics at PR time, BEFORE smoke-test CI.
//
// Mirror of internal/identity/ports/route_registration_test.go per ADR 0049.
// Catches pattern overlaps that would panic at server startup, NOT at
// remote CI smoke time.

type stubVerifier struct{}

//nolint:nilnil // stub-test-double; method body unreachable in this arch test
func (stubVerifier) Verify(string) (*jwt.Claims, error) { return nil, nil }

type stubStampValidator struct{}

func (stubStampValidator) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

// TestArch_RouteRegistration_NoConflicts wires AddRoutes against a
// fresh ServeMux + fails on any panic from Go's pattern-overlap detector.
// <50ms; joins task test:arch.
func TestArch_RouteRegistration_NoConflicts(t *testing.T) {
	t.Parallel()

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("route registration panicked — Go 1.22+ ServeMux\n"+
				"detected a pattern overlap. Per ADR 0049 URL-design rule:\n"+
				"  - lookups by non-primary-key use query params (?slug=, ?email=)\n"+
				"    instead of path segments (/by-slug/{slug})\n"+
				"  - tenant-scoped sub-resources use a literal segment after\n"+
				"    {tenantId} (/tenants/{id}/audit/events, not /activity)\n"+
				"Fix the new route, don't relax this gate.\n\n"+
				"panic: %v", r)
		}
	}()

	mux := http.NewServeMux()
	ports.AddRoutes(mux, nil, app.Application{}, stubVerifier{}, stubStampValidator{})
}

// route_spec_test.go — TestArch_ guard preventing drift between the
// documents Go HTTP route table and api/openapi.yaml.
//
// Per ADR 0050: every /api/v1/files route in code MUST have a
// matching operation in api/openapi.yaml + vice versa.
//
// Mirror of internal/companysettings/ports/route_spec_test.go, scoped to the
// `/api/v1/files` prefix. Each module owns its own drift gate
// per the canonical layout (PR #31 ADR 0050 §"drift gates are
// PER-MODULE since each module owns its corner of the URL space").

const filesCodeRoutesPath = "http.go"
const filesSpecPath = "../../../api/openapi.yaml"

// documentsOwnedPrefixes are the URL namespaces THIS module owns.
var documentsOwnedPrefixes = []string{"/api/v1/files", "/api/v1/documents"}

func owned(path string) bool {
	return slices.ContainsFunc(documentsOwnedPrefixes, func(p string) bool { return strings.HasPrefix(path, p) })
}

type filesRouteKey struct {
	method string
	path   string
}

func (r filesRouteKey) String() string { return r.method + " " + r.path }

// TestArch_RouteHasSpecOperation diffs code-side routes vs spec-side
// operations under /api/v1/files — both sets must be equal.
//
// Scope: production — the test scans the module http.go + the project
// OpenAPI spec; test files are not in scope per ADR 0050.
func TestArch_RouteHasSpecOperation(t *testing.T) {
	t.Parallel()

	codeRoutes, err := extractCodeRoutes(filesCodeRoutesPath)
	if err != nil {
		t.Fatalf("extract code routes: %v", err)
	}
	specRoutes, err := extractSpecRoutes(filesSpecPath)
	if err != nil {
		t.Fatalf("extract spec routes: %v", err)
	}

	codeSet := make(map[filesRouteKey]struct{}, len(codeRoutes))
	for _, r := range codeRoutes {
		codeSet[r] = struct{}{}
	}
	specSet := make(map[filesRouteKey]struct{}, len(specRoutes))
	for _, r := range specRoutes {
		specSet[r] = struct{}{}
	}

	var codeOrphans, specOrphans []filesRouteKey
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
	slices.SortFunc(codeOrphans, func(a, b filesRouteKey) int { return strings.Compare(a.String(), b.String()) })
	slices.SortFunc(specOrphans, func(a, b filesRouteKey) int { return strings.Compare(a.String(), b.String()) })

	if len(codeOrphans) == 0 && len(specOrphans) == 0 {
		return
	}
	t.Logf("OpenAPI ↔ documents code-route drift detected (per ADR 0050).")
	t.Logf("Total: %d code routes, %d spec operations under %v",
		len(codeSet), len(specSet), documentsOwnedPrefixes)
	for _, r := range codeOrphans {
		t.Errorf("  CODE→ %s — add to api/openapi.yaml or remove the mux.Handle", r)
	}
	for _, r := range specOrphans {
		t.Errorf("  SPEC→ %s — wire in ports.AddRoutes or remove the spec entry", r)
	}
}

func extractCodeRoutes(path string) ([]filesRouteKey, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []filesRouteKey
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
		if !owned(p) {
			return true
		}
		out = append(out, filesRouteKey{method: method, path: p})
		return true
	})
	return out, nil
}

func extractSpecRoutes(path string) ([]filesRouteKey, error) {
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
	var out []filesRouteKey
	for specPath, ops := range spec.Paths {
		if !owned(specPath) {
			continue
		}
		for verb := range ops {
			if _, ok := verbs[strings.ToLower(verb)]; !ok {
				continue
			}
			out = append(out, filesRouteKey{
				method: strings.ToUpper(verb),
				path:   specPath,
			})
		}
	}
	return out, nil
}
