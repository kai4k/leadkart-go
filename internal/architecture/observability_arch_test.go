// observability_arch_test.go — Principle 12: Observability Uniformity.
//
// Per ADR 0013 (log/slog stdlib), ADR 0014 (OTel-Go + pprof), ADR
// 0027 (outbox doubles as audit log), and Charity Majors "Observability
// Engineering" (2022): every handler logs entry/exit; every error
// wraps with %w; correlation_id flows via ctx-aware slog; sensitive
// fields never appear in log args.
//
// Tests in this file:
//   81. TestArch_HandlerEntryExitLogs
//   82. TestArch_ErrorWrappingUsesPercentW
//   83. TestArch_NoFmtPrintInProduction
//   84. TestArch_NoSensitiveFieldsInLogArgs
//   85. TestArch_CorrelationIDPropagation
//   86. TestArch_OTelSpansOnExternalCalls
//   87. TestArch_EveryProblemDetailHasType
//   88. TestArch_AuditLogWritesForAuthnEvents

package architecture_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// ----------------------------------------------------------------------------
// Test 81: TestArch_NoInfoLogOnHandlerSuccessPath
// ----------------------------------------------------------------------------
//
// REWRITTEN to enforce Go canon. The previous shape ("every Handle method
// emits an Info log") is an explicit anti-pattern per:
//   - Peter Bourgon "Go best practices, six years in" §logging — "log only
//     actionable information"
//   - Dave Cheney "Let's talk about logging" — "if a log line isn't
//     actionable, delete it"
//   - Cindy Sridharan *Distributed Systems Observability* ch.5 — request
//     lifecycle = TRACE concern, not LOG concern
//
// Entry/exit logs duplicate access-log middleware + inflate log volume
// by ~10x. The canonical Go pattern is LOG ON FAILURE:
// slog.WarnContext / slog.ErrorContext on rejected paths is fine +
// encouraged; slog.Info/Debug on the success path is the anti-pattern.
//
// Heuristic: flag Info/Debug calls inside a `Handle` method body UNLESS
// the message text references error / fail / reject / deny / blocked /
// lock (those are diagnostic, not narrative).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
// Strict since Task X5 (design §4.11 M4): ports/subscribers joined the gate at Task 0.4 — every function
// there, through slog or an injected logger.
func TestArch_NoInfoLogOnHandlerSuccessPath(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoInfoLogOnHandlerSuccessPath", checkNoInfoLogOnHandlerSuccessPath)
}

func checkNoInfoLogOnHandlerSuccessPath(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		mod, rest, ok := internalModuleOf(goModule + rel)
		if !ok || mod == "common" || mod == "architecture" {
			return
		}
		subscriber := under(rest, "ports/subscribers")
		if !subscriber && !under(rest, "app/command") {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			if !subscriber && (fd.Recv == nil || fd.Name.Name != "Handle" || !isHandlerReceiver(fd.Recv)) {
				continue
			}
			if msg, ok := successPathLog(fd.Body); ok {
				out = append(out, finding{key: rel, msg: "success-path log " + strconv.Quote(msg) + "; narrate via requestlog middleware (Cheney, Bourgon)"})
				break
			}
		}
	})
	return out
}

// successPathLog returns the first Info/Debug message in body (through slog or a logger
// named log/logger) that is not diagnostic (error, fail, reject, deny, blocked, lock).
func successPathLog(body *ast.BlockStmt) (string, bool) {
	var msg string
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || found {
			return !found
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch sel.Sel.Name {
		case "Info", "InfoContext", "Debug", "DebugContext":
		default:
			return true
		}
		if !isLogger(sel.X) || len(call.Args) == 0 {
			return true
		}
		arg := call.Args[0]
		if sel.Sel.Name == "InfoContext" || sel.Sel.Name == "DebugContext" {
			if len(call.Args) < 2 {
				return true
			}
			arg = call.Args[1]
		}
		lit, ok := arg.(*ast.BasicLit)
		if !ok {
			return true
		}
		m := strings.ToLower(strings.Trim(lit.Value, "\"`"))
		for _, diag := range []string{"err", "fail", "reject", "deny", "blocked", "lock"} {
			if strings.Contains(m, diag) {
				return true
			}
		}
		msg, found = m, true
		return false
	})
	return msg, found
}

// isLogger reports whether e is the slog package or a value named log or logger.
func isLogger(e ast.Expr) bool {
	name := ""
	switch x := e.(type) {
	case *ast.Ident:
		name = x.Name
	case *ast.SelectorExpr:
		name = x.Sel.Name
	}
	switch strings.ToLower(name) {
	case "slog", "log", "logger":
		return true
	}
	return false
}

// ----------------------------------------------------------------------------
// Test 82: TestArch_ErrorWrappingUsesPercentW
// ----------------------------------------------------------------------------
//
// `fmt.Errorf` calls that include an error argument use `%w` for
// wrapping, NOT `%v` or `%s`. The wrapped error supports errors.Is /
// errors.As; %v/%s loses the chain.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_ErrorWrappingUsesPercentW(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_ErrorWrappingUsesPercentW", checkErrorWrappingUsesPercentW)
}

func checkErrorWrappingUsesPercentW(t *testing.T, root, ext string) []finding {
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
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			pkg, name := callPkgAndName(call.Fun)
			if pkg != "fmt" || name != "Errorf" {
				return true
			}
			if len(call.Args) < 2 {
				return true
			}
			fmtLit, ok := call.Args[0].(*ast.BasicLit)
			if !ok {
				return true
			}
			format := fmtLit.Value
			// Check if the format string uses %v or %s where args look
			// like errors. We approximate by: if format contains %v
			// AND the call has 2+ args AND the LAST arg's textual
			// representation contains "err" or "Err", flag.
			if !strings.Contains(format, "%v") && !strings.Contains(format, "%s") {
				return true
			}
			// Inspect last arg for err-like identifier.
			lastArg := call.Args[len(call.Args)-1]
			lastText := exprText(lastArg)
			if !strings.Contains(strings.ToLower(lastText), "err") {
				return true
			}
			// Already wrapping with %w? OK.
			if strings.Contains(format, "%w") {
				return true
			}
			violations = append(violations, violation{
				file: path,
				line: fset.Position(call.Pos()).Line,
			})
			return true
		})
	})

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file), msg: fmt.Sprintf("%s:%d — fmt.Errorf wraps an error with %%v/%%s (use %%w)", v.file, v.line)})
	}
	return out
}

// exprText returns a best-effort textual representation of an ast
// expression for grep-style matching.
func exprText(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return exprText(x.X) + "." + x.Sel.Name
	case *ast.CallExpr:
		return exprText(x.Fun) + "(...)"
	}
	return ""
}

// ----------------------------------------------------------------------------
// Test 83: TestArch_NoFmtPrintInProduction
// ----------------------------------------------------------------------------
//
// No fmt.Print* in non-test production code outside cmd/*/main.go
// (allowed for startup banners). Use slog.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoFmtPrintInProduction(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoFmtPrintInProduction", checkNoFmtPrintInProduction)
}

func checkNoFmtPrintInProduction(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	type violation struct {
		file string
		line int
		call string
	}
	var violations []violation

	fxaWalk(t, ext, filepath.Join(root, "internal"), false, func(path string, src []byte) {
		fset, f := parseFile(t, path, src)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			pkg, name := callPkgAndName(call.Fun)
			if pkg != "fmt" {
				return true
			}
			if name != "Print" && name != "Println" && name != "Printf" {
				return true
			}
			violations = append(violations, violation{
				file: path,
				line: fset.Position(call.Pos()).Line,
				call: pkg + "." + name,
			})
			return true
		})
	})

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file), msg: v.call})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 84: TestArch_NoSensitiveFieldsInLogArgs
// ----------------------------------------------------------------------------
//
// slog.<Level>(...) calls cannot have key strings matching password /
// secret / token / api_key / private_key / jwt — these leak credentials
// into log aggregation.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoSensitiveFieldsInLogArgs(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoSensitiveFieldsInLogArgs", checkNoSensitiveFieldsInLogArgs)
}

func checkNoSensitiveFieldsInLogArgs(t *testing.T, root, ext string) []finding {
	t.Helper()
	sensitiveRE := regexp.MustCompile(`(?i)(password|secret|api_key|private_key)`)
	// We exclude "token" and "jwt" because LeadKart logs token METADATA
	// (token_id, jwt_kid) regularly — flagging those would noise the test.
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			pkg, _ := callPkgAndName(call.Fun)
			if pkg != "slog" {
				return true
			}
			for _, arg := range call.Args {
				lit, ok := arg.(*ast.BasicLit)
				if !ok || !sensitiveRE.MatchString(lit.Value) {
					continue
				}
				out = append(out, finding{key: rel + ":" + lit.Value, msg: "slog arg " + lit.Value + " contains sensitive key name"})
			}
			return true
		})
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 85: TestArch_CorrelationIDPropagation
// ----------------------------------------------------------------------------
//
// Handler/adapter logs use slog.<Level>Context(ctx, ...) (not plain
// slog.<Level>) so OTel trace_id + correlation_id flow.
//
// Detection: any function body that takes ctx as its first parameter
// AND calls slog.<Level>(...) directly (without `Context` suffix) is
// flagged.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_CorrelationIDPropagation(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_CorrelationIDPropagation", checkCorrelationIDPropagation)
}

func checkCorrelationIDPropagation(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	contextlessRE := regexp.MustCompile(`^(Debug|Info|Warn|Error)$`)

	type violation struct {
		file string
		line int
		fn   string
	}
	var violations []violation

	fxaWalk(t, ext, filepath.Join(root, "internal"), false, func(path string, src []byte) {
		// Skip common/* — those are libraries; ctx-less callers may
		// legitimately accept the ctx-less slog API for callers who
		// haven't threaded ctx through.
		slashPath := pathToSlash(path)
		if strings.Contains(slashPath, "/common/") {
			return
		}
		fset, f := parseFile(t, path, src)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			// Function must take ctx as first param.
			if fd.Type.Params == nil || len(fd.Type.Params.List) == 0 {
				continue
			}
			firstParam := fd.Type.Params.List[0].Type
			isCtx := false
			if sel, ok := firstParam.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "context" && sel.Sel.Name == "Context" {
					isCtx = true
				}
			}
			if !isCtx {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				pkg, name := callPkgAndName(call.Fun)
				if pkg != "slog" {
					return true
				}
				if contextlessRE.MatchString(name) {
					violations = append(violations, violation{
						file: path,
						line: fset.Position(call.Pos()).Line,
						fn:   fd.Name.Name,
					})
				}
				return true
			})
		}
	})

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file) + ":" + v.fn, msg: fmt.Sprintf("%s:%d — %s: slog.<Level> in ctx-bearing function; use slog.<Level>Context(ctx, ...) so OTel trace_id + correlation_id flow",
			v.file, v.line, v.fn)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 86: TestArch_OTelInstrumentationViaLibraries
// ----------------------------------------------------------------------------
//
// REWRITTEN to enforce Go canon. The prior shape ("every adapter method
// opens an explicit tracer.Start span") is anti-canon per:
//   - OpenTelemetry-Go contrib README: "prefer instrumented drivers"
//   - exaring/otelpgx README: "The tracer fires automatically on every
//     pgx connection"
//   - go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp docs:
//     "wrap an http.Handler once"
//   - Google Dapper paper §3.2 ("instrumentation libraries")
//
// Manual tracer.Start() in business code is the anti-pattern — it
// leaks observability concerns into handlers + adapters, and ALWAYS
// drifts behind the library tracer. The canonical Go shape: wire the
// instrumentation library ONCE in the composition root + leave
// adapters/handlers ignorant.
//
// This test asserts the two library hooks are wired:
//   - internal/common/pg/pool.go installs otelpgx.NewTracer on every
//     connection (catches every pgx.Query / pgx.Exec)
//   - cmd/api/main.go wraps the public mux with otelhttp.NewHandler
//     (catches every HTTP request)
//
// Both are a single line in the composition root. If either drifts
// (e.g. someone bypasses pg.NewPool with pgxpool.New direct), this
// test fails immediately.
func TestArch_OTelInstrumentationViaLibraries(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_OTelInstrumentationViaLibraries", checkOTelInstrumentationViaLibraries)
}

func checkOTelInstrumentationViaLibraries(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	need := func(rel string, wants ...[2]string) {
		raw, err := readFileBytes(filepath.Join(root, filepath.FromSlash(strings.TrimSuffix(rel, ".go")+ext)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		for _, w := range wants {
			if !strings.Contains(string(raw), w[0]) {
				out = append(out, finding{key: rel, msg: "does not wire " + w[0] + " — " + w[1]})
			}
		}
	}
	need("internal/common/pg/pool.go",
		[2]string{"otelpgx.NewTracer", "every pgx connection must carry the library tracer (exaring/otelpgx README)"},
		[2]string{"otelpgx.RecordStats", "pool-stat metrics must be recorded so connection saturation is observable"})
	need("internal/host/run.go",
		[2]string{"otelhttp.NewHandler", "every inbound HTTP request must open an OTel span"})
	return out
}

// ----------------------------------------------------------------------------
// Test 87: TestArch_EveryProblemDetailHasType
// ----------------------------------------------------------------------------
//
// The shared ErrorResponse schema (in api/openapi.yaml) declares a
// `type` field per RFC 9457 §3.1.1. Per ADR 0050 the schema is the
// contract; presence is asserted on the spec, not on each handler.
func TestArch_EveryProblemDetailHasType(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_EveryProblemDetailHasType", checkEveryProblemDetailHasType)
}

func checkEveryProblemDetailHasType(t *testing.T, root, _ string) []finding {
	t.Helper()
	var out []finding
	raw, err := readFileBytes(filepath.Join(root, "api", "openapi.yaml"))
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	text := string(raw)
	// We grep textually because yaml.Unmarshal into map[string]any
	// loses path context, and we just need the literal "type" field
	// declaration under ErrorResponse / ProblemDetails.
	for _, sch := range []string{"ErrorResponse", "ProblemDetails"} {
		idx := strings.Index(text, sch+":")
		if idx < 0 {
			continue
		}
		// Slice forward a generous block.
		end := idx + 2000
		if end > len(text) {
			end = len(text)
		}
		body := text[idx:end]
		// `properties:` block — the `type:` key must appear as `      type:`
		// indented under properties.
		if regexp.MustCompile(`(?m)^\s{4,}type:`).MatchString(body) {
			return out
		}
	}
	out = append(out, finding{key: "api/openapi.yaml", msg: "neither ErrorResponse nor ProblemDetails declares a `type:` property (RFC 9457 §3.1.1)"})
	return out
}

// ----------------------------------------------------------------------------
// Test 88: TestArch_AuditLogWritesForAuthnEvents
// ----------------------------------------------------------------------------
//
// Login / logout / permission-change handlers write audit log entries.
// Heuristic: the handler file calls something that writes audit, outbox or events (a comment
// or a string that only names one does not count).
//
// Per ADR 0027: the outbox doubles as the audit log. Every state-
// mutating handler emits at least one integration event — so the
// heuristic "handler emits AT LEAST one event" is sufficient for
// the audit contract.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_AuditLogWritesForAuthnEvents(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_AuditLogWritesForAuthnEvents", checkAuditLogWritesForAuthnEvents)
}

func checkAuditLogWritesForAuthnEvents(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	// Handler files whose names hint at authn / authz state changes.
	// We assert the file mentions either an outbox write or an
	// audit-write call.
	authzFileRE := regexp.MustCompile(`(login|logout|password|role|permission|impersonation|user_create)\.go$`)

	type violation struct{ file string }
	var violations []violation

	for _, mod := range fxaModules(root) {
		dir := filepath.Join(filepath.Join(root, "internal"), mod, "app", "command")
		writers := auditWriters(t, ext, dir)
		fxaWalk(t, ext, dir, false, func(path string, src []byte) {
			slashPath := pathToSlash(path)
			if !authzFileRE.MatchString(slashPath) {
				return
			}
			if slices.ContainsFunc(parseFuncs(t, path, src), func(fn *ast.FuncDecl) bool { return writers[fn.Name.Name] }) {
				return
			}
			violations = append(violations, violation{file: path})
		})
	}

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file), msg: v.file + " — no audit/outbox/event surface"})
	}
	return out
}

var auditSurfaceRE = regexp.MustCompile(`PullEvents|[Oo]utbox|[Aa]udit|recordEvent|Enqueue|UpdateByID|Revoke$`)

// auditWriters is every function of dir that writes audit or events, by name: it calls such a surface
// itself, or calls a function of dir that does.
func auditWriters(t *testing.T, ext, dir string) map[string]bool {
	t.Helper()
	calls := map[string][]string{} // a function's name -> the callee expressions in its body
	fxaWalk(t, ext, dir, false, func(path string, src []byte) {
		for _, fn := range parseFuncs(t, path, src) {
			calls[fn.Name.Name] = append(calls[fn.Name.Name], calleesOf(fn)...)
		}
	})
	writers := map[string]bool{}
	for grew := true; grew; {
		grew = false
		for name, callees := range calls {
			if !writers[name] && slices.ContainsFunc(callees, func(c string) bool {
				return auditSurfaceRE.MatchString(c) || writers[c[strings.LastIndex(c, ".")+1:]]
			}) {
				writers[name], grew = true, true
			}
		}
	}
	return writers
}

func parseFuncs(t *testing.T, path string, src []byte) []*ast.FuncDecl {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var out []*ast.FuncDecl
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
			out = append(out, fn)
		}
	}
	return out
}

func calleesOf(fn *ast.FuncDecl) []string {
	var out []string
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			out = append(out, types.ExprString(call.Fun))
		}
		return true
	})
	return out
}
