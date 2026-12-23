// modern_go_arch_test.go — Go 1.26+ idioms + banned-dependency gates.
//
// Per ADR 0034 (Go 1.26+), ADR 0013 (log/slog stdlib), CLAUDE.md
// "Banned" list, and Stripe / Square / PayPal canon on money handling.

package architecture_test

import (
	"fmt"
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// ----------------------------------------------------------------------------
// Test 11: TestArch_NoInterfaceEmpty
// ----------------------------------------------------------------------------
//
// Enforces: ADR 0034 (Go 1.26+) — `interface{}` is forbidden in
// hand-written code. Use `any` (Go 1.18+ alias). Generated files
// (sqlc, mocks, oapi-codegen) are exempt — `walkGoFiles` skips them
// via the canonical "Code generated ... DO NOT EDIT" marker.
//
// EXCEPTION: lines carrying a `// nolint:` directive (the file's
// author has explicitly opted out + accepted ownership of the
// violation).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoInterfaceEmpty(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoInterfaceEmpty", checkNoInterfaceEmpty)
}

func checkNoInterfaceEmpty(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	type violation struct {
		file string
		line int
		text string
	}
	var violations []violation

	fxaWalk(t, ext, filepath.Join(root, "internal"), false, func(path string, src []byte) {
		fset, f := parseFile(t, path, src)
		ast.Inspect(f, func(n ast.Node) bool {
			it, ok := n.(*ast.InterfaceType)
			if !ok {
				return true
			}
			if it.Methods != nil && len(it.Methods.List) > 0 {
				return true
			}
			pos := fset.Position(it.Pos())
			// Read the line; skip if it contains a nolint directive.
			lineText := readLine(string(src), pos.Line)
			if strings.Contains(lineText, "// nolint:") || strings.Contains(lineText, "//nolint:") {
				return true
			}
			violations = append(violations, violation{
				file: path,
				line: pos.Line,
				text: strings.TrimSpace(lineText),
			})
			return true
		})
	})

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file), msg: fmt.Sprintf("%s:%d — %s", v.file, v.line, v.text)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 12: TestArch_NoLogPackage
// ----------------------------------------------------------------------------
//
// Enforces: ADR 0013 — structured logging via `log/slog` (stdlib).
// The bare `log` package emits unstructured text + has no levels +
// no context propagation; using it bypasses every observability
// invariant the project ships (correlation IDs, tenant context,
// OTel span linkage). No exceptions.
func TestArch_NoLogPackage(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoLogPackage", checkNoLogPackage)
}

func checkNoLogPackage(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, true, func(rel string, src []byte) {
		for _, imp := range parseImports(t, rel, src) {
			if imp == "log" {
				out = append(out, finding{key: rel, msg: `imports plain "log"; use "log/slog" (ADR 0013)`})
			}
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 13: TestArch_NoBannedDeps
// ----------------------------------------------------------------------------
//
// Enforces: CLAUDE.md "Banned" list + ADR 0004 (sqlc/pgx) + ADR 0013
// (log/slog). Parses go.mod and rejects DIRECT require statements for
// any dependency on the banned list. Indirect transitives are
// tolerated — they ride in via legitimate direct deps (e.g.
// `sirupsen/logrus` is pulled in transitively by testcontainers-go
// but no LeadKart code imports it directly).
//
// Detection: scan go.mod for direct require entries (not indirect).
func TestArch_NoBannedDeps(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoBannedDeps", checkNoBannedDeps)
}

func checkNoBannedDeps(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	banned := map[string]string{
		"gorm.io":                      "GORM is banned per ADR 0004 (sqlc + pgx is the canon)",
		"entgo.io":                     "Ent is banned per ADR 0004 (rejected after deep validation; see plan §G.D)",
		"bob.io":                       "bob is banned per ADR 0004",
		"github.com/gorilla/websocket": "gorilla/websocket is banned per ADR 0016 (coder/websocket is the canon)",
		"go.uber.org/zap":              "zap is banned per ADR 0013 (log/slog stdlib only)",
		"github.com/sirupsen/logrus":   "logrus is banned per ADR 0013 — DIRECT imports forbidden (indirect via testcontainers-go is tolerated)",
		"github.com/Masterminds/sprig": "sprig is banned (templating bloat)",
	}

	goMod := filepath.Join(root, "go.mod")
	raw, err := os.ReadFile(goMod)
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}

	// Parse go.mod lines. A direct require has form:
	//   <path> <version>
	// inside a `require (` block, OR
	//   require <path> <version>
	// Indirect requires carry a trailing `// indirect` comment.
	type violation struct {
		dep    string
		reason string
	}
	var violations []violation

	inRequireBlock := false
	for _, line := range strings.Split(string(raw), "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "//") || trim == "" {
			continue
		}
		if strings.HasPrefix(trim, "require (") {
			inRequireBlock = true
			continue
		}
		if inRequireBlock && trim == ")" {
			inRequireBlock = false
			continue
		}

		var depLine string
		switch {
		case inRequireBlock:
			depLine = trim
		case strings.HasPrefix(trim, "require "):
			depLine = strings.TrimSpace(strings.TrimPrefix(trim, "require"))
		default:
			continue
		}

		// Skip indirects.
		if strings.Contains(depLine, "// indirect") {
			continue
		}
		// Split into path + version (+ optional comment).
		fields := strings.Fields(depLine)
		if len(fields) < 1 {
			continue
		}
		dep := fields[0]
		for prefix, reason := range banned {
			if dep == prefix || strings.HasPrefix(dep, prefix+"/") {
				violations = append(violations, violation{dep: dep, reason: reason})
			}
		}
	}

	for _, v := range violations {
		out = append(out, finding{key: v.dep, msg: fmt.Sprintf("%s — %s", v.dep, v.reason)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 14: TestArch_NoMustInRequestPath
// ----------------------------------------------------------------------------
//
// Enforces: CLAUDE.md ctor-patterns — `MustNewX` is an ANTI-PATTERN in
// request paths. Limited to constructor-like names (Must + Verb where
// Verb ∈ {New, Parse, Compile, Load, Init, Build, Open, Create,
// Configure}) to avoid false positives on legitimate domain methods
// like `MustChangePassword()` (a boolean getter on Person).
//
// Scope: non-test files under internal/<module>/{app,ports,adapters}/.
// (domain/ already does its own validation via factories returning err.)
//
// EXCEPTIONS:
//   - `init()` functions — init-time panics are tolerated.
//   - Package-level `var x = pkg.MustX(...)` — init-time too.
//
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoMustInRequestPath(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoMustInRequestPath", checkNoMustInRequestPath)
}

func checkNoMustInRequestPath(t *testing.T, root, ext string) []finding {
	t.Helper()
	// constructorMustRE matches `MustNew`, `MustParse`, `MustCompile`,
	// `MustLoad`, `MustInit`, `MustBuild`, `MustOpen`, `MustCreate`,
	// `MustConfigure`. Allows trailing PascalCase to match concrete
	// ctor names like `MustNewIssuer`.
	constructorMustRE := regexp.MustCompile(`^Must(New|Parse|Compile|Load|Init|Build|Open|Create|Configure)([A-Z]\w*)?$`)
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		mod, rest, ok := internalModuleOf(goModule + rel)
		if !ok || mod == "common" || mod == "architecture" || !(under(rest, "app") || under(rest, "ports") || under(rest, "adapters")) {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		// Every FuncDecl that is NOT an init function: no Must* call in its body.
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Name.Name == "init" {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if name := callName(call.Fun); name != "" && constructorMustRE.MatchString(name) {
					out = append(out, finding{key: rel + ":" + name, msg: name + " called inside a function body; panicking constructors are init-time and tests only"})
				}
				return true
			})
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 15: TestArch_NoFloat64ForMoney
// ----------------------------------------------------------------------------
//
// Enforces: Stripe canon — money is stored + computed as `int64` in
// the SMALLEST unit (paise for INR; cents for USD). Floating-point
// representation loses precision on cents-level arithmetic + leads to
// the classic "$0.30 - $0.10 - $0.10 - $0.10 != 0" bug. Per Square /
// PayPal / Adyen guides: never represent monetary amounts as float.
//
// Detection: AST walk every FieldDecl / GenDecl; if the field/var
// name matches the money-related regex AND the type is float32/64,
// fail. Case-insensitive name match.
//
// Scope: every non-generated non-test Go file under internal/.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoFloat64ForMoney(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoFloat64ForMoney", checkNoFloat64ForMoney)
}

func checkNoFloat64ForMoney(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	// Money-related identifiers (case-insensitive).
	moneyRE := regexp.MustCompile(`(?i)(^|_)(money|paise|amount|price|cost|balance|fee|payment|charge|refund|debit|credit|fare|tax|gst_amount)($|_)`)

	isFloatType := func(t ast.Expr) bool {
		id, ok := t.(*ast.Ident)
		if !ok {
			return false
		}
		return id.Name == "float32" || id.Name == "float64"
	}

	type violation struct {
		file string
		line int
		name string
		typ  string
	}
	var violations []violation

	fxaWalk(t, ext, filepath.Join(root, "internal"), false, func(path string, src []byte) {
		fset, f := parseFile(t, path, src)
		ast.Inspect(f, func(n ast.Node) bool {
			// Struct field declarations.
			if st, ok := n.(*ast.StructType); ok && st.Fields != nil {
				for _, field := range st.Fields.List {
					if !isFloatType(field.Type) {
						continue
					}
					for _, name := range field.Names {
						if moneyRE.MatchString(name.Name) {
							violations = append(violations, violation{
								file: path,
								line: fset.Position(field.Pos()).Line,
								name: name.Name,
								typ:  typeName(field.Type),
							})
						}
					}
				}
			}
			// Var / Const declarations.
			if gd, ok := n.(*ast.GenDecl); ok && (gd.Tok == token.VAR || gd.Tok == token.CONST) {
				for _, spec := range gd.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok || vs.Type == nil {
						continue
					}
					if !isFloatType(vs.Type) {
						continue
					}
					for _, name := range vs.Names {
						if moneyRE.MatchString(name.Name) {
							violations = append(violations, violation{
								file: path,
								line: fset.Position(name.Pos()).Line,
								name: name.Name,
								typ:  typeName(vs.Type),
							})
						}
					}
				}
			}
			return true
		})
	})

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file) + ":" + v.name, msg: fmt.Sprintf("%s:%d — %s %s (money field/var must not be float)", v.file, v.line, v.name, v.typ)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 56: TestArch_OmitzeroNotOmitempty
// ----------------------------------------------------------------------------
//
// Per Go 1.24+ idiom: JSON struct tags on slice/map/pointer fields use
// `omitzero` (added in Go 1.24) NOT `omitempty`. The historical
// `omitempty` semantics are bizarre for slices/maps (only nil omits;
// empty literal doesn't) and a foot-gun for callers.
//
// EXCEPTION: time.Time fields can use either — omitempty special-cases
// the zero time properly; pre-1.24 codebases still use that idiom.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_OmitzeroNotOmitempty(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_OmitzeroNotOmitempty", checkOmitzeroNotOmitempty)
}

func checkOmitzeroNotOmitempty(t *testing.T, root, ext string) []finding {
	t.Helper()
	// Match `json:"...,omitempty"` on slice/map/pointer fields.
	jsonTagRE := regexp.MustCompile(`json:"[^"]*,omitempty"`)
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			st, ok := n.(*ast.StructType)
			if !ok || st.Fields == nil {
				return true
			}
			for _, field := range st.Fields.List {
				if field.Tag == nil || !jsonTagRE.MatchString(field.Tag.Value) || typeIsTime(field.Type) {
					continue
				}
				// Only slice/map/pointer types are flagged.
				switch field.Type.(type) {
				case *ast.ArrayType, *ast.MapType, *ast.StarExpr:
					for _, fn := range field.Names {
						out = append(out, finding{key: rel + ":" + fn.Name, msg: "field " + fn.Name + " uses ,omitempty; use ,omitzero (Go 1.24+)"})
					}
				}
			}
			return true
		})
	})
	return out
}

// typeIsTime reports whether a type expr names time.Time or *time.Time.
func typeIsTime(e ast.Expr) bool {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	return id.Name == "time" && sel.Sel.Name == "Time"
}

// ----------------------------------------------------------------------------
// Test 57: TestArch_ModernForRange
// ----------------------------------------------------------------------------
//
// Per Go 1.22+: `for i := 0; i < N; i++` where N is a constant int
// literal should be `for i := range N`. The new shape is shorter +
// emphasises "iterate N times, no condition gymnastics".
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_ModernForRange(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_ModernForRange", checkModernForRange)
}

func checkModernForRange(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	type violation struct {
		file string
		line int
	}
	var violations []violation

	fxaWalk(t, ext, filepath.Join(root, "internal"), false, func(path string, src []byte) {
		fset, f := parseFile(t, path, src)
		ast.Inspect(f, func(n ast.Node) bool {
			fs, ok := n.(*ast.ForStmt)
			if !ok || fs.Init == nil || fs.Cond == nil || fs.Post == nil {
				return true
			}
			// Init: `i := 0`.
			as, ok := fs.Init.(*ast.AssignStmt)
			if !ok || as.Tok != token.DEFINE || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
				return true
			}
			litZero, ok := as.Rhs[0].(*ast.BasicLit)
			if !ok || litZero.Kind != token.INT || litZero.Value != "0" {
				return true
			}
			// Cond: `i < <int-literal>`.
			be, ok := fs.Cond.(*ast.BinaryExpr)
			if !ok || be.Op != token.LSS {
				return true
			}
			litN, ok := be.Y.(*ast.BasicLit)
			if !ok || litN.Kind != token.INT {
				return true
			}
			// Post: `i++`.
			inc, ok := fs.Post.(*ast.IncDecStmt)
			if !ok || inc.Tok != token.INC {
				return true
			}
			violations = append(violations, violation{
				file: path,
				line: fset.Position(fs.Pos()).Line,
			})
			return true
		})
	})

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file), msg: fmt.Sprintf("%s:%d — for i := 0; i < <lit>; i++ (use range)", v.file, v.line)})
	}
	return out
}

// ============================================================================
// Principle X — Pure-domain channel-shape (1 test added per the comprehensive
// catalog brief).
// ============================================================================

// ----------------------------------------------------------------------------
// X1: TestArch_NoMakeChannelWithoutSize
// ----------------------------------------------------------------------------
//
// `make(chan T)` (unbuffered) blocks the sender until a receiver is
// ready — that's a coordination tool, not a data-flow tool. Drift
// signal: an accidental unbuffered chan in a producer/consumer
// shape silently turns the producer into the consumer's
// latency-buddy.
//
// Allow-list: explicit `// arch-test:signal-channel <reason>` for
// the legitimate "wake-up signal" pattern.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoMakeChannelWithoutSize(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoMakeChannelWithoutSize", checkNoMakeChannelWithoutSize)
}

func checkNoMakeChannelWithoutSize(t *testing.T, root, ext string) []finding {
	t.Helper()
	unbufRE := regexp.MustCompile(`make\(\s*chan\s+\w+\s*\)`)
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		lines := strings.Split(string(src), "\n")
		for i, ln := range lines {
			if !unbufRE.MatchString(ln) {
				continue
			}
			if strings.Contains(ln, "arch-test:signal-channel") {
				continue
			}
			// Check the prior line for the marker too.
			if i > 0 && strings.Contains(lines[i-1], "arch-test:signal-channel") {
				continue
			}
			out = append(out, finding{key: rel, msg: "make(chan T) without buffer size (unbuffered = coordination, not flow); opt out: arch-test:signal-channel"})
			return
		}
	})
	return out
}

// ============================================================================
// Principles Q + R — Numeric precision + Timezone discipline (5 tests added).
// Q catches money-as-int64 violations; R catches accidental local-tz reads.
// ============================================================================

// ----------------------------------------------------------------------------
// Q1: TestArch_PercentagesAsBasisPoints
// ----------------------------------------------------------------------------
//
// Percentage fields (e.g. tax_rate) MUST be expressed as basis
// points (integer; 1bp = 0.01%). Stripe canon: floats in money
// shapes are silent rounding bugs.
//
// Predicate: struct fields with names ending `_rate`, `_pct`,
// `_percent` flagged unless renamed to `_bps` AND typed as an int
// kind. Soft (opt-out via marker).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_PercentagesAsBasisPoints(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_PercentagesAsBasisPoints", checkPercentagesAsBasisPoints)
}

func checkPercentagesAsBasisPoints(t *testing.T, root, ext string) []finding {
	t.Helper()
	fieldRE := regexp.MustCompile(`(\w+(?:_rate|_pct|_percent))\s+(\w+)`)
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if strings.Contains(rel, "/adapters/db/") {
			return
		}
		body := stripGoComments(string(src))
		// Find struct-field decls with the offending suffix.
		for _, m := range fieldRE.FindAllStringSubmatch(body, -1) {
			// Allow if explicitly opt-out.
			if strings.Contains(body, "arch-test:non-bps-percentage") {
				continue
			}
			out = append(out, finding{key: rel + ":" + m[1], msg: m[1] + " " + m[2] + ": percentage field doesn't use *_bps + int (Stripe canon)"})
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// Q2: TestArch_NoFloatInPersistedDecimals
// ----------------------------------------------------------------------------
//
// float32 / float64 in struct fields tagged for DB persistence is
// a known rounding-bug source for money. Use int64 (smallest unit)
// or pgtype.Numeric.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoFloatInPersistedDecimals(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoFloatInPersistedDecimals", checkNoFloatInPersistedDecimals)
}

func checkNoFloatInPersistedDecimals(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	floatDBRE := regexp.MustCompile(`(\w+)\s+(?:float32|float64)\s+\x60[^\x60]*db:"`)
	fxaWalk(t, ext, filepath.Join(root, "internal"), false, func(path string, src []byte) {
		slash := pathToSlash(path)
		if strings.Contains(slash, "/adapters/db/") {
			return
		}
		for _, m := range floatDBRE.FindAllStringSubmatch(stripGoComments(string(src)), -1) {
			out = append(out, finding{fxaKey(root, path) + ":" + m[1], slash + ": " + m[1] + " float field tagged for DB persistence (use int64 or pgtype.Numeric)"})
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// R1: TestArch_NoTimeLocalInBusiness
// ----------------------------------------------------------------------------
//
// `time.Local` / `time.LoadLocation` outside UTC-formatting helpers
// is an accidental-local-timezone hazard. LeadKart serves Indian
// pharma but stores UTC end-to-end (BRD canon).
//
// Allow-list: cmd/ binaries that legitimately format for user
// display.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoTimeLocalInBusiness(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoTimeLocalInBusiness", checkNoTimeLocalInBusiness)
}

func checkNoTimeLocalInBusiness(t *testing.T, root, ext string) []finding {
	t.Helper()
	// `time.LoadLocation` is legitimate for VALIDATION (testing that a user-supplied IANA tz
	// string is parseable). Only a captured result (`loc, err := time.LoadLocation(...)`) is flagged.
	loadRE := regexp.MustCompile(`(\w+),\s*err\s*:?=\s*time\.LoadLocation\(`)
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		body := stripGoComments(string(src))
		if strings.Contains(body, "time.Local") {
			out = append(out, finding{key: rel + ":time.Local", msg: "time.Local in business code; UTC end-to-end (BRD canon)"})
		}
		for _, m := range loadRE.FindAllStringSubmatch(body, -1) {
			if m[1] != "_" {
				out = append(out, finding{key: rel + ":time.LoadLocation", msg: "captures time.LoadLocation result into " + m[1] + "; UTC end-to-end (BRD canon)"})
			}
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// R2: TestArch_TimeParsedAsUTCAtBoundary
// ----------------------------------------------------------------------------
//
// `time.Parse(layout, s)` returns a Time without an explicit Location
// when the layout has no zone segment. Every `time.Parse` call MUST
// either be followed by `.UTC()` OR use a layout that includes a
// timezone token (Z, -07:00, etc.).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_TimeParsedAsUTCAtBoundary(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_TimeParsedAsUTCAtBoundary", checkTimeParsedAsUTCAtBoundary)
}

func checkTimeParsedAsUTCAtBoundary(t *testing.T, root, ext string) []finding {
	t.Helper()
	parseRE := regexp.MustCompile(`time\.Parse\(\s*("[^"]+")`)
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		body := string(src)
		for _, m := range parseRE.FindAllStringSubmatchIndex(body, -1) {
			layout := body[m[2]:m[3]]
			// Layout that includes a TZ token is OK.
			if strings.Contains(layout, "Z") || strings.Contains(layout, "MST") ||
				strings.Contains(layout, "-07") || strings.Contains(layout, "-0700") {
				continue
			}
			// Look for `.UTC()` within 80 chars of the call.
			end := min(m[1]+80, len(body))
			if strings.Contains(body[m[1]:end], ".UTC()") {
				continue
			}
			out = append(out, finding{key: rel + ":" + strings.Trim(layout, `"`), msg: "time.Parse without a TZ-bearing layout or a .UTC() follow-up"})
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// R3: TestArch_NoNewTimeFormatStrings
// ----------------------------------------------------------------------------
//
// `time.Format` argument must be a stdlib layout constant
// (RFC3339Nano, RFC3339, Kitchen, etc.) or a constant declared at
// package level — never a string literal. Bare layout strings drift
// across the codebase + break interop.
//
// Soft predicate: bare-string literals in time.Format calls
// outside test code.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoNewTimeFormatStrings(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoNewTimeFormatStrings", checkNoNewTimeFormatStrings)
}

func checkNoNewTimeFormatStrings(t *testing.T, root, ext string) []finding {
	t.Helper()
	formatRE := regexp.MustCompile(`\.Format\(\s*"([^"]+)"\s*\)`)
	layoutRE := regexp.MustCompile(`(01|02|2006|15:04|Mon|Jan)`)

	// Layouts that have a stdlib constant equivalent — using the
	// literal is fine (the constant maps to the same string).
	stdlibLayouts := map[string]bool{
		"2006-01-02":                          true, // time.DateOnly
		"15:04:05":                            true, // time.TimeOnly
		"2006-01-02 15:04:05":                 true, // time.DateTime
		"2006-01-02T15:04:05Z07:00":           true, // time.RFC3339
		"2006-01-02T15:04:05.999999999Z07:00": true, // time.RFC3339Nano
	}

	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		body := stripGoComments(string(src))
		for _, m := range formatRE.FindAllStringSubmatch(body, -1) {
			layout := m[1]
			if !layoutRE.MatchString(layout) || stdlibLayouts[layout] {
				continue
			}
			out = append(out, finding{key: rel + ":" + layout, msg: "time.Format with a non-stdlib inline layout literal; use a constant"})
		}
	})
	return out
}

// ============================================================================
// Principle MG — additional Go 1.24-1.25 modern-idiom gates (the genuine
// gaps not already covered by ModernForRange / OmitzeroNotOmitempty /
// BenchmarksUseBLoop / TestsUseTContext / ErrorsAsOverTypeAssertion /
// CustomErrorsImplementIs). Each was confirmed already-clean in production
// before gating.
// ============================================================================

// ----------------------------------------------------------------------------
// MG1: TestArch_RangeOverSplitUsesSeq
// ----------------------------------------------------------------------------
//
// Per Go 1.24+: when the ONLY use of a Split/Fields result is to iterate
// it in a `for range`, use the allocation-free iterator variants —
// strings.SplitSeq / strings.FieldsSeq / bytes.SplitSeq / bytes.FieldsSeq —
// instead of strings.Split / strings.Fields / bytes.Split / bytes.Fields
// (which allocate the full []string up front).
//
// Detection: a `*ast.RangeStmt` whose range expression X is a direct call
// to strings.Split / strings.Fields / bytes.Split / bytes.Fields.
//
// Scope: production — non-test files under internal/. The arch-test suite
// + integration-event arch tests legitimately range over strings.Split in
// _test.go (line-by-line source scanning) and are out of scope.
// Production was confirmed clean before this gate landed.
//
// arch-test:no-negative-fixture — the recorded RED→GREEN proof is the
// mutation test in the deliverable (introduce a production
// `for _, x := range strings.Split(...)` → RED). A committed fixture would
// itself be the banned shape; the AST range-over-Split matcher IS the
// fitness function.
//
// arch-test:no-synctest — purely-static AST analysis test.
func TestArch_RangeOverSplitUsesSeq(t *testing.T) {
	t.Parallel()

	// pkg.Fn → the Seq replacement to suggest.
	splitFns := map[string]map[string]string{
		"strings": {"Split": "SplitSeq", "Fields": "FieldsSeq"},
		"bytes":   {"Split": "SplitSeq", "Fields": "FieldsSeq"},
	}

	type violation struct {
		file string
		line int
		repl string
	}
	var violations []violation

	walkGoFiles(t, internalDir(t), false, func(path string, src []byte) {
		fset, f := parseFile(t, path, src)
		ast.Inspect(f, func(n ast.Node) bool {
			rs, ok := n.(*ast.RangeStmt)
			if !ok {
				return true
			}
			call, ok := rs.X.(*ast.CallExpr)
			if !ok {
				return true
			}
			pkg, name := callPkgAndName(call.Fun)
			fns, ok := splitFns[pkg]
			if !ok {
				return true
			}
			seq, ok := fns[name]
			if !ok {
				return true
			}
			violations = append(violations, violation{
				file: pathToSlash(path),
				line: fset.Position(rs.Pos()).Line,
				repl: pkg + "." + seq,
			})
			return true
		})
	})

	if len(violations) > 0 {
		t.Errorf("%d production `for range %s.Split/Fields(...)` loop(s) — use the Go 1.24 iterator variant (no up-front slice allocation):", len(violations), "strings|bytes")
		for _, v := range violations {
			t.Errorf("  %s:%d — range over Split/Fields; use %s instead", v.file, v.line, v.repl)
		}
	}
}

// ----------------------------------------------------------------------------
// MG2: TestArch_WaitGroupUsesWgGo
// ----------------------------------------------------------------------------
//
// Per Go 1.25+: spawning a goroutine tracked by a sync.WaitGroup is
// `wg.Go(fn)` — which captures the Add+Done bookkeeping — NOT the legacy
// `wg.Add(1); go func() { defer wg.Done(); ... }()` triad (one missed
// Done / mis-counted Add is a deadlock or early-return bug).
//
// Detection (low-false-positive, structural): a `go func(){...}()`
// statement whose spawned closure body contains a `wg.Done()` /
// `<x>.Done()` call. The presence of a WaitGroup .Done() inside a
// hand-spawned goroutine is the unambiguous legacy shape — atomic
// counters (.Add(1) on atomic.Int64) never call .Done(), so they don't
// trip. (We key off Done(), not Add(1), precisely to avoid the
// atomic-counter false positive the brief flags.)
//
// Scope: production — non-test files under internal/. The sole production
// WaitGroup user (internal/common/obs/health.go) already uses wg.Go();
// production was confirmed clean before this gate landed.
//
// arch-test:no-negative-fixture — the recorded RED→GREEN proof is the
// mutation test in the deliverable (rewrite health.go's wg.Go(...) back
// into wg.Add(1)+go func(){defer wg.Done()} → RED). A committed fixture
// would itself be the banned shape; the AST go-func-with-Done matcher IS
// the fitness function.
//
// arch-test:no-synctest — purely-static AST analysis test.
func TestArch_WaitGroupUsesWgGo(t *testing.T) {
	t.Parallel()

	type violation struct {
		file string
		line int
	}
	var violations []violation

	// closureCallsDone reports whether the FuncLit body contains a
	// `<x>.Done()` call (the WaitGroup.Done bookkeeping that wg.Go folds in).
	closureCallsDone := func(lit *ast.FuncLit) bool {
		found := false
		ast.Inspect(lit.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if sel.Sel.Name == "Done" && len(call.Args) == 0 {
				found = true
				return false
			}
			return true
		})
		return found
	}

	walkGoFiles(t, internalDir(t), false, func(path string, src []byte) {
		fset, f := parseFile(t, path, src)
		ast.Inspect(f, func(n ast.Node) bool {
			gs, ok := n.(*ast.GoStmt)
			if !ok {
				return true
			}
			lit, ok := gs.Call.Fun.(*ast.FuncLit)
			if !ok || lit.Body == nil {
				return true
			}
			if closureCallsDone(lit) {
				violations = append(violations, violation{
					file: pathToSlash(path),
					line: fset.Position(gs.Pos()).Line,
				})
			}
			return true
		})
	})

	if len(violations) > 0 {
		t.Errorf("%d hand-spawned `go func(){ defer wg.Done(); ... }()` goroutine(s) — Go 1.25: use wg.Go(fn), which folds the Add/Done bookkeeping in and can't desync the counter:", len(violations))
		for _, v := range violations {
			t.Errorf("  %s:%d — go func with wg.Done() (use wg.Go(func(){ ... }))", v.file, v.line)
		}
	}
}

// ----------------------------------------------------------------------------
// MG3: TestArch_NoHandRolledMinMax
// ----------------------------------------------------------------------------
//
// Per Go 1.21+: `min` and `max` are predeclared builtins for ordered
// types. A hand-rolled top-level `func min(a, b int) int` / `func max(...)`
// shadows the builtin and is dead weight. Ban a top-level (non-method)
// FuncDecl named min/max that takes exactly two same-typed comparable
// (numeric/string) parameters — the builtin's shape. Domain helpers like
// `maxCursorTime(...)` or a 3-arg `min(...)` clamp are NOT named exactly
// min/max with the builtin's 2-arg shape, so they never trip.
//
// Scope: production — non-test files under internal/. The lone hand-rolled
// `func min(a, b int) int` lives in meta_arch_test.go (a _test.go file,
// out of scope); production was confirmed clean before this gate landed.
//
// arch-test:no-negative-fixture — the recorded RED→GREEN proof is the
// mutation test in the deliverable (add a production `func min(a, b int)
// int` → RED). A committed fixture would itself be the banned shape; the
// AST func-decl matcher IS the fitness function.
//
// arch-test:no-synctest — purely-static AST analysis test.
func TestArch_NoHandRolledMinMax(t *testing.T) {
	t.Parallel()

	numericOrString := map[string]bool{
		"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
		"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
		"uintptr": true, "float32": true, "float64": true, "string": true,
		"byte": true, "rune": true,
	}

	// twoOrderedSameTypedParams reports whether the param list is exactly
	// two parameters of the SAME numeric/string type — the builtin min/max
	// shape. Accepts both `(a, b int)` and `(a int, b int)`.
	twoOrderedSameTypedParams := func(fl *ast.FieldList) bool {
		if fl == nil {
			return false
		}
		var types []string
		for _, fld := range fl.List {
			id, ok := fld.Type.(*ast.Ident)
			if !ok || !numericOrString[id.Name] {
				return false
			}
			n := len(fld.Names)
			if n == 0 {
				n = 1
			}
			for range n {
				types = append(types, id.Name)
			}
		}
		return len(types) == 2 && types[0] == types[1]
	}

	type violation struct {
		file string
		line int
		name string
	}
	var violations []violation

	walkGoFiles(t, internalDir(t), false, func(path string, src []byte) {
		fset, f := parseFile(t, path, src)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv != nil { // methods are not the shadow
				continue
			}
			if fd.Name.Name != "min" && fd.Name.Name != "max" {
				continue
			}
			if !twoOrderedSameTypedParams(fd.Type.Params) {
				continue
			}
			violations = append(violations, violation{
				file: pathToSlash(path),
				line: fset.Position(fd.Pos()).Line,
				name: fd.Name.Name,
			})
		}
	})

	if len(violations) > 0 {
		t.Errorf("%d hand-rolled top-level func min/max shadowing the Go 1.21 builtins — delete it and use the predeclared min/max:", len(violations))
		for _, v := range violations {
			t.Errorf("  %s:%d — func %s(a, b T) T (use the builtin)", v.file, v.line, v.name)
		}
	}
}

// ----------------------------------------------------------------------------
// MG4: TestArch_NoLegacySortPackage
// ----------------------------------------------------------------------------
//
// Per Go 1.21+ the `slices` package supersedes the reflection-based
// `sort` convenience funcs:
//
//   - sort.Slice / sort.SliceStable  → slices.SortFunc / slices.SortStableFunc
//     (int-returning comparator via cmp.Compare / cmp.Or; swap args for DESC)
//   - sort.Strings / sort.Ints / sort.Float64s → slices.Sort
//
// The sort.Slice family takes a `func(i, j int) bool` less-func and sorts
// via runtime reflection (reflect.Swapper) — slower, untyped (the closure
// indexes the slice by int, defeating the type system). slices.SortFunc is
// generic and typed. The sort.Strings/Ints/Float64s helpers are likewise
// one-line slices.Sort calls now.
//
// Scope: ALL .go under internal/ (includeTests=true). The earlier
// production-only carve-out was removed in the Go-canon sweep (ADR 0066):
// arch + route_spec tests carried the bulk of the legacy calls and a
// single approach must hold everywhere, not just in production.
//
// Detection (AST, low-false-positive): a *ast.CallExpr whose callee is the
// qualified selector sort.<Func> for one of the superseded names. Keyed off
// pkg+name so a method named Slice on some other receiver never trips, and
// string-literal / comment mentions of "sort.Slice" are ignored (not AST
// call nodes). sort.Sort and sort.Search are NOT banned — they have no
// drop-in slices replacement.
//
// arch-test:no-negative-fixture — RED→GREEN proof is the mutation test in
// the deliverable (reintroduce a sort.Slice call → RED; revert → GREEN). A
// committed fixture would itself be the banned shape; the AST matcher IS
// the fitness function.
//
// arch-test:no-synctest — purely-static AST analysis test.
func TestArch_NoLegacySortPackage(t *testing.T) {
	t.Parallel()

	// Superseded by slices. Maps name → the canonical replacement shown in
	// the failure message.
	replacement := map[string]string{
		"Slice":       "slices.SortFunc(s, func(a, b T) int {...})",
		"SliceStable": "slices.SortStableFunc(s, func(a, b T) int {...})",
		"Strings":     "slices.Sort(s)",
		"Ints":        "slices.Sort(s)",
		"Float64s":    "slices.Sort(s)",
	}

	type violation struct {
		file string
		line int
		fn   string
	}
	var violations []violation

	walkGoFiles(t, internalDir(t), true, func(path string, src []byte) {
		fset, f := parseFile(t, path, src)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			pkg, name := callPkgAndName(call.Fun)
			if pkg != "sort" {
				return true
			}
			if _, banned := replacement[name]; !banned {
				return true
			}
			violations = append(violations, violation{
				file: pathToSlash(path),
				line: fset.Position(call.Pos()).Line,
				fn:   "sort." + name,
			})
			return true
		})
	})

	if len(violations) > 0 {
		t.Errorf("%d legacy sort.* call(s) — Go 1.21: use the slices package instead of the reflection-based sort convenience funcs:", len(violations))
		for _, v := range violations {
			name := v.fn[len("sort."):]
			t.Errorf("  %s:%d — %s(...) → %s", v.file, v.line, v.fn, replacement[name])
		}
	}
}

// ----------------------------------------------------------------------------
// MG5: TestArch_NoAddressOfThrowawayLocal
// ----------------------------------------------------------------------------
//
// Go 1.26 extended new() to accept an expression: new(true) → *bool,
// new(42) → *int, new("x") → *string. The pre-1.26 idiom — declare a
// throwaway local solely to take its address — is now superseded:
//
//	t := true        ->   return new(true)
//	return &t
//
// This gate flags exactly that shape and nothing fuzzier: a `x := <literal>`
// (basic literal, or the predeclared true/false) immediately followed by a
// `return ... &x ...`. The narrow "assign-a-constant-then-return-its-address"
// match keeps false positives at zero — conditional nil-on-zero helpers
// (pgconv.ZeroToNil) and `&param` returns are NOT this shape and are left
// alone (new() always yields a non-nil pointer; those need the nil branch).
//
// Scope: production (.go under internal/, non-test). new(expr) in tests is
// a nice-to-have, not a correctness concern, and test fixtures occasionally
// want a named local for clarity.
//
// arch-test:no-negative-fixture — RED→GREEN proof is the mutation test
// (reintroduce `t := true; return &t` → RED; revert → GREEN). A committed
// fixture would be the banned shape itself.
//
// arch-test:no-synctest — purely-static AST analysis test.
func TestArch_NoAddressOfThrowawayLocal(t *testing.T) {
	t.Parallel()

	type violation struct {
		file string
		line int
		name string
	}
	var violations []violation

	isConstLiteral := func(e ast.Expr) bool {
		switch v := e.(type) {
		case *ast.BasicLit:
			return true
		case *ast.Ident:
			return v.Name == "true" || v.Name == "false"
		}
		return false
	}
	// returnsAddressOf reports whether a return statement yields &name among
	// its results.
	returnsAddressOf := func(ret *ast.ReturnStmt, name string) bool {
		for _, r := range ret.Results {
			u, ok := r.(*ast.UnaryExpr)
			if !ok || u.Op != token.AND {
				continue
			}
			if id, ok := u.X.(*ast.Ident); ok && id.Name == name {
				return true
			}
		}
		return false
	}

	walkGoFiles(t, internalDir(t), false, func(path string, src []byte) {
		fset, f := parseFile(t, path, src)
		ast.Inspect(f, func(n ast.Node) bool {
			block, ok := n.(*ast.BlockStmt)
			if !ok {
				return true
			}
			for i := 0; i+1 < len(block.List); i++ {
				assign, ok := block.List[i].(*ast.AssignStmt)
				if !ok || assign.Tok != token.DEFINE ||
					len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
					continue
				}
				lhs, ok := assign.Lhs[0].(*ast.Ident)
				if !ok || lhs.Name == "_" {
					continue
				}
				if !isConstLiteral(assign.Rhs[0]) {
					continue
				}
				ret, ok := block.List[i+1].(*ast.ReturnStmt)
				if !ok || !returnsAddressOf(ret, lhs.Name) {
					continue
				}
				violations = append(violations, violation{
					file: pathToSlash(path),
					line: fset.Position(assign.Pos()).Line,
					name: lhs.Name,
				})
			}
			return true
		})
	})

	if len(violations) > 0 {
		t.Errorf("%d throwaway-local-then-address site(s) — Go 1.26: return new(<literal>) instead of `x := lit; return &x`:", len(violations))
		for _, v := range violations {
			t.Errorf("  %s:%d — `%s := <lit>; return &%s` → `return new(<lit>)`", v.file, v.line, v.name, v.name)
		}
	}
}

// ----------------------------------------------------------------------------
// MG6: TestArch_TimeFieldsUseOmitzero
// ----------------------------------------------------------------------------
//
// Go 1.24 added the `omitzero` json tag option. For time.Time / time.Duration
// `omitempty` is wrong or useless: a value-typed time.Time is never "empty"
// (it has no comparable-to-empty zero the encoder recognises), so omitempty
// silently never omits; omitzero omits the zero value as intended. Even for
// *time.Time, omitzero is the canonical, consistent choice.
//
// This gate flags any struct field of type time.Time / time.Duration (value
// or pointer) whose json tag carries `omitempty`. Use `omitzero`.
//
// Scope: production struct definitions (.go under internal/, non-test).
//
// arch-test:no-negative-fixture — RED→GREEN proof is the mutation test
// (re-add `omitempty` on a *time.Time field → RED; revert → GREEN).
//
// arch-test:no-synctest — purely-static AST analysis test.
func TestArch_TimeFieldsUseOmitzero(t *testing.T) {
	t.Parallel()

	isTimeType := func(e ast.Expr) bool {
		if star, ok := e.(*ast.StarExpr); ok {
			e = star.X
		}
		sel, ok := e.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok || pkg.Name != "time" {
			return false
		}
		return sel.Sel.Name == "Time" || sel.Sel.Name == "Duration"
	}

	type violation struct {
		file  string
		line  int
		field string
	}
	var violations []violation

	walkGoFiles(t, internalDir(t), false, func(path string, src []byte) {
		fset, f := parseFile(t, path, src)
		ast.Inspect(f, func(n ast.Node) bool {
			st, ok := n.(*ast.StructType)
			if !ok || st.Fields == nil {
				return true
			}
			for _, field := range st.Fields.List {
				if field.Tag == nil || !isTimeType(field.Type) {
					continue
				}
				tag := reflect.StructTag(strings.Trim(field.Tag.Value, "`"))
				jsonTag, ok := tag.Lookup("json")
				if !ok {
					continue
				}
				hasOmitempty := false
				for opt := range strings.SplitSeq(jsonTag, ",") {
					if opt == "omitempty" {
						hasOmitempty = true
					}
				}
				if !hasOmitempty {
					continue
				}
				name := "?"
				if len(field.Names) > 0 {
					name = field.Names[0].Name
				}
				violations = append(violations, violation{
					file:  pathToSlash(path),
					line:  fset.Position(field.Pos()).Line,
					field: name,
				})
			}
			return true
		})
	})

	if len(violations) > 0 {
		t.Errorf("%d time.Time/time.Duration field(s) tagged json:\",omitempty\" — Go 1.24: use \",omitzero\":", len(violations))
		for _, v := range violations {
			t.Errorf("  %s:%d — field %s", v.file, v.line, v.field)
		}
	}
}
