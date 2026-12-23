// tdl_strict_arch_test.go — STRICT TDL canon fitness functions.
//
// These tests close the specific gaps that allowed parallel patterns to
// coexist in LeadKart-Go during ADR 0062's "explicit-tenantID push"
// (and the earlier drifts that motivated ADRs 0047, 0062, this file).
// Each TestArch_TDL* below codifies one position from
// docs/doctrine/tdl_canon.md. Read that doc for the WHY; this file is
// the mechanical gate.
//
// Why "strict" as a separate file? The existing arch suite is broad +
// general-doctrine; this file pins TDL-SPECIFIC takes that diverge
// from generic Clean Architecture (fakes-not-mocks, no-service-layer,
// no-ctx-smuggled-domain-values, repository-not-per-use-case). When a
// future PR weakens one of these, the failure message points at
// docs/doctrine/tdl_canon.md so the reviewer can audit the trade-off
// against the canonical source rather than the local interpretation.
//
// FAILURE MODES CAUGHT (each maps 1:1 to a Test* below):
//
//   - tenancy.FromContext leaking into app/ → ctx-smuggled tenant ID
//     in parallel with explicit parameter (the ADR 0062 drift).
//   - validate:"…" struct tags on domain or Command/Query types →
//     business validation in struct metadata instead of aggregate
//     methods (the "Single Model" anti-pattern).
//   - Repository method names outside the closed grammar → moved to
//     TestArch_TDL_RepositoryGrammar (repository_grammar_arch_test.go).
//   - Mock-generation tools (mockery/gomock/testify/mock) imported in
//     production tests → snapshot mocks freeze interface evolution.
//   - Handler types with Handle methods deviating from the canonical
//     (ctx, X) error / (ctx, X) (Y, error) shape.
//   - `service/` directory under internal/<module>/ containing handler
//     types or business logic (TDL allows service/ only as the
//     composition root: NewApplication + cleanup).
//
// arch-test:parallel-safe-file — every Test* below uses read-only AST
//   walks; no shared mutable state.

package architecture_test

import (
	"fmt"
	"go/ast"
	"regexp"
	"strings"
	"testing"
)

// ----------------------------------------------------------------------------
// TestArch_TDL_NoTenancyFromContextInApp
// ----------------------------------------------------------------------------
//
// Position (tdl_canon.md §4): context.Context carries TRANSPORT metadata
// only (deadlines, cancellation, request-id, trace span). Domain values
// — tenant.ID, aggregate.ID, business state — flow as EXPLICIT
// parameters on commands / queries / Repository methods.
//
// The bug class: two code paths that both "know the current tenant"
// disagree, and the discrepancy is invisible at the call site. The
// ADR 0062 refactor (Phase 7) hit this exact failure — ctx-GUC and
// explicit-parameter tenant transport both ran for months until one
// audit noticed they diverged for a single membership lookup. With
// explicit parameters, the mismatch is a compile error.
//
// The boundary extraction happens at ports/ middleware (which calls
// tenancy.FromContext to pull the JWT-projected tenant from the request)
// and at internal/common/pg/ (which binds the ID into the SQL GUC).
// Everything in between (app/ command + query handlers, domain/) MUST
// pass tenant.ID as an explicit function parameter.
//
// Scope: production — applies to non-test files only. Test fixtures
// freely construct ctx with tenancy.WithID, so test-side discipline is
// out of scope here (and would produce only false positives).
func TestArch_TDL_NoTenancyFromContextInApp(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_TDL_NoTenancyFromContextInApp", checkNoTenancyFromContextInApp)
}

func checkNoTenancyFromContextInApp(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	examined := 0
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if !inModuleLayer(rel, "app") {
			return
		}
		examined++
		for i, line := range strings.Split(string(src), "\n") {
			if strings.Contains(line, "tenancy.FromContext") && !strings.Contains(line, "// arch-test:tdl-ctx-tenancy-allowed") {
				out = append(out, finding{key: rel, msg: fmt.Sprintf("line %d: tenancy.FromContext inside app/ — forbidden per TDL canon §4 (explicit tenant.ID parameter; docs/doctrine/tdl_canon.md, ADR 0062)", i+1)})
			}
		}
	})
	return append(out, vacuous(examined, "app/ file")...)
}

// ----------------------------------------------------------------------------
// TestArch_TDL_NoValidateTagsInDomain
// ----------------------------------------------------------------------------
//
// Position (tdl_canon.md §11): business invariants live in aggregate
// constructors + mutators, NOT in struct tags. The
// `validate:"…"` go-playground/validator tags are the
// transport-layer's tool — they belong on DTO types under ports/, not
// on domain entities.
//
// Bug class: business rules encoded in struct tags are invisible on
// any code path that bypasses the tag-validating adapter (subscriber
// dispatch, internal admin tooling, future event-replay flows).
// Putting validation in domain methods means EVERY construction path
// is gated by the same rules.
//
// Scope: production — applies to non-test files only. Test fixtures
// may construct synthetic structs for negative-fixture validation
// of the rule itself.
func TestArch_TDL_NoValidateTagsInDomain(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_TDL_NoValidateTagsInDomain", checkNoValidateTagsInDomain)
}

func checkNoValidateTagsInDomain(t *testing.T, root, ext string) []finding {
	t.Helper()
	validateTagRE := regexp.MustCompile("`[^`]*validate:\"[^\"]+\"[^`]*`")
	var out []finding
	examined := 0
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if !inModuleLayer(rel, "domain") {
			return
		}
		examined++
		for i, line := range strings.Split(stripGoComments(string(src)), "\n") {
			if validateTagRE.MatchString(line) {
				out = append(out, finding{key: rel, msg: fmt.Sprintf("line %d: validate:\"…\" tag inside domain/ — forbidden per TDL canon §11", i+1)})
			}
		}
	})
	return append(out, vacuous(examined, "domain/ file")...)
}

// ----------------------------------------------------------------------------
// TestArch_TDL_NoValidateTagsOnCommandsOrQueries
// ----------------------------------------------------------------------------
//
// Position (tdl_canon.md §11): Command + Query structs are plain data
// passed handler-to-handler — neither validator tags nor business
// checks belong on them. Translation chain: DTO (ports/, may have
// validate: tags) → Command/Query (app/, no tags) → Domain methods
// (validation lives here).
//
// Scope: production — applies to non-test files only. Same rationale
// as TestArch_TDL_NoValidateTagsInDomain.
func TestArch_TDL_NoValidateTagsOnCommandsOrQueries(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_TDL_NoValidateTagsOnCommandsOrQueries", checkNoValidateTagsOnCommandsOrQueries)
}

func checkNoValidateTagsOnCommandsOrQueries(t *testing.T, root, ext string) []finding {
	t.Helper()
	validateTagRE := regexp.MustCompile("`[^`]*validate:\"[^\"]+\"[^`]*`")
	var out []finding
	examined := 0
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if !inModuleLayer(rel, "app") {
			return
		}
		examined++
		for i, line := range strings.Split(stripGoComments(string(src)), "\n") {
			if validateTagRE.MatchString(line) {
				out = append(out, finding{key: rel, msg: fmt.Sprintf("line %d: validate:\"…\" tag inside app/ — forbidden per TDL canon §11", i+1)})
			}
		}
	})
	return append(out, vacuous(examined, "app/ file")...)
}

// ----------------------------------------------------------------------------
// TestArch_TDL_NoMockGenerationTools
// ----------------------------------------------------------------------------
//
// Position (tdl_canon.md §6): "All Pub/Sub implementations are passing
// the same test suite" — TDL prefers FAKES (faithful in-memory impls
// that pass the same contract test the SQL adapter passes) over mocks
// (snapshot-frozen call expectations). Mock-generation tools couple
// test maintenance to interface evolution + lose the "behaviour-
// equivalent" property fakes give.
//
// Allow `testify/require` + `testify/assert` (assertion sugar, not
// mocks). Forbid `testify/mock`, `gomock`, `mockery`-generated stubs.
func TestArch_TDL_NoMockGenerationTools(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_TDL_NoMockGenerationTools", checkNoMockGenerationTools)
}

func checkNoMockGenerationTools(t *testing.T, root, ext string) []finding {
	t.Helper()
	forbidden := map[string]string{
		"github.com/stretchr/testify/mock": "testify/mock",
		"go.uber.org/mock":                 "gomock",
		"go.uber.org/mock/gomock":          "gomock",
		"github.com/golang/mock/gomock":    "gomock",
		"github.com/vektra/mockery":        "mockery",
	}
	var out []finding
	examined := 0
	walkSources(t, root, "internal", ext, true, func(rel string, src []byte) {
		examined++
		for _, imp := range importPaths(parseSource(t, rel, src)) {
			if tool, banned := forbidden[imp]; banned {
				out = append(out, finding{key: rel, msg: fmt.Sprintf("imports %q (%s) — use a hand-written FakeRepository per TDL canon §6", imp, tool)})
			}
		}
	})
	return append(out, vacuous(examined, "Go file")...)
}

// ----------------------------------------------------------------------------
// TestArch_TDL_HandlerSignatureStrict
// ----------------------------------------------------------------------------
//
// Position (tdl_canon.md §5): every command/query handler exposes
// EXACTLY ONE exported Handle method with one of two signatures:
//
//	Handle(ctx context.Context, cmd X) error
//	Handle(ctx context.Context, q X) (Y, error)
//
// No "HandleAsync", no overloaded Handle*ByThing variants, no
// SignatureSugar (`Cancel(ctx, id)`). The signature uniformity is
// what lets generic decorators / middleware wrap every handler.
//
// Scope: production — applies to non-test files only. Tests construct
// handler instances + invoke Handle directly; they do not declare new
// Handler types.
func TestArch_TDL_HandlerSignatureStrict(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_TDL_HandlerSignatureStrict", checkHandlerSignatureStrict)
}

func checkHandlerSignatureStrict(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	examined := 0
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		parts := strings.Split(rel, "/")
		if !inModuleLayer(rel, "app") || len(parts) < 5 || (parts[3] != "command" && parts[3] != "query") {
			return
		}
		examined++
		f := parseSource(t, rel, src)
		// Collect Handler types declared in this file.
		handlerTypes := map[string]bool{}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gd.Specs {
				if ts, ok := spec.(*ast.TypeSpec); ok && strings.HasSuffix(ts.Name.Name, "Handler") {
					handlerTypes[ts.Name.Name] = true
				}
			}
		}
		// Track which handler types have a Handle method.
		hasHandle := map[string]bool{}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || len(fd.Recv.List) == 0 || fd.Name.Name != "Handle" {
				continue
			}
			recvType := receiverTypeName(fd.Recv.List[0].Type)
			if !handlerTypes[recvType] {
				continue
			}
			hasHandle[recvType] = true
			if !handlerHasCanonicalSignature(fd) {
				out = append(out, finding{key: rel + ":" + recvType, msg: "Handle signature deviates from Handle(ctx, X) error / Handle(ctx, X) (Y, error)"})
			}
		}
		// A handler with no Handle method is not a usable handler.
		for typ := range handlerTypes {
			if !hasHandle[typ] {
				out = append(out, finding{key: rel + ":" + typ, msg: "no exported Handle method"})
			}
		}
	})
	return append(out, vacuous(examined, "app/command or app/query file")...)
}

func receiverTypeName(e ast.Expr) string {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func handlerHasCanonicalSignature(fd *ast.FuncDecl) bool {
	// Params: exactly (ctx, X)
	if fd.Type.Params == nil || fd.Type.Params.NumFields() != 2 {
		return false
	}
	first := fd.Type.Params.List[0]
	if first.Type == nil {
		return false
	}
	if !typeIsContextContext(first.Type) {
		return false
	}
	// Results: exactly (error) or (X, error)
	if fd.Type.Results == nil {
		return false
	}
	switch fd.Type.Results.NumFields() {
	case 1:
		return typeIsError(fd.Type.Results.List[0].Type)
	case 2:
		return typeIsError(fd.Type.Results.List[1].Type)
	}
	return false
}

func typeIsContextContext(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	return pkg.Name == "context" && sel.Sel.Name == "Context"
}

func typeIsError(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "error"
}

// No `internal/<module>/service/` dir test lives here — that rule is
// enforced by TestArch_EveryModuleHasFourLayers in layout_arch_test.go,
// which fatals on ANY non-canonical top-level dir (broader coverage +
// stricter failure mode). Duplicating it here would only add audit
// surface, not safety. See tdl_canon.md §5 + §12.

// ----------------------------------------------------------------------------
// TestArch_TDL_NoSetterMethodsOnAggregates
// ----------------------------------------------------------------------------
//
// Position (tdl_canon.md §2): aggregates expose BEHAVIOUR methods
// ("ScheduleTraining()"), not setters ("SetAvailability(state)").
// Setters let any caller put the aggregate in any state regardless of
// business rules — defeating the "always-valid-in-memory" rule the
// ctor enforces.
//
// Heuristic: scan domain/<aggregate>/*.go (excluding _test.go); flag
// exported methods on aggregate-typed receivers whose name begins with
// "Set". Allowlist via an `// arch-test:tdl-setter-allowed reason:…`
// comment on the method (for genuine domain verbs that happen to
// start with "Set" — e.g. "SetUp" as part of a multi-word verb).
//
// Scope: production — applies to non-test files only. Domain aggregate
// methods are declared in production .go files; tests don't extend
// aggregate APIs.
func TestArch_TDL_NoSetterMethodsOnAggregates(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_TDL_NoSetterMethodsOnAggregates", checkNoSetterMethodsOnAggregates)
}

func checkNoSetterMethodsOnAggregates(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	examined := 0
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if !inModuleLayer(rel, "domain") {
			return
		}
		examined++
		fset, f := parseFile(t, rel, src)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || !ast.IsExported(fd.Name.Name) {
				continue
			}
			// True setter pattern only: `Settings()` / `Setup()` are not setters.
			if !looksLikeSetter(fd.Name.Name) || hasNearbyDirective(f, fd, "tdl-setter-allowed") {
				continue
			}
			out = append(out, finding{key: rel + ":" + fd.Name.Name, msg: fmt.Sprintf("line %d: Set* method on a domain aggregate — forbidden per TDL canon §2; use a domain verb", fset.Position(fd.Pos()).Line)})
		}
	})
	return append(out, vacuous(examined, "domain/ file")...)
}

// looksLikeSetter reports whether name matches the true setter
// pattern: "Set" followed by an uppercase letter. Excludes nouns +
// verbs that happen to begin with the letters "Set" (Settings, Setup,
// Setpoint, etc.).
func looksLikeSetter(name string) bool {
	if !strings.HasPrefix(name, "Set") || len(name) < 4 {
		return false
	}
	c := name[3]
	return c >= 'A' && c <= 'Z'
}

// hasNearbyDirective returns true if the comment immediately preceding
// the given declaration contains the directive (after the `// arch-test:`
// prefix).
func hasNearbyDirective(_ *ast.File, fd *ast.FuncDecl, directive string) bool {
	if fd.Doc != nil {
		for _, c := range fd.Doc.List {
			if hasArchTestDirective(c.Text, directive) {
				return true
			}
		}
	}
	return false
}
