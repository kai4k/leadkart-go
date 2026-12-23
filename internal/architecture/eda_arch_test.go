// eda_arch_test.go — Principle 4: Event-Driven Communication.
//
// Per ADR 0001 (modular monolith), ADR 0008 (Watermill messaging),
// ADR 0027 (outbox doubles as audit), and ADR 0051 (per-module
// integrationevents/ as the anti-corruption layer): modules communicate
// ONLY via integration events on the bus. The tests here enforce that
// policy mechanically — drift becomes a PR-time failure, not a
// 3-month-later cloud-CI flake.
//
// Tests in this file:
//   24. TestArch_NoCrossModuleImports
//   25. TestArch_SubscribersInPortsSubscribers
//   27. TestArch_SubscribersAreIdempotent
//   28. TestArch_IntegrationEventsHaveTopicMethod
//   29. TestArch_IntegrationEventsAreTenantScopedOrPlatform
//   30. TestArch_AppPublishesViaOutboxNotBus
//
// (Tests 26 = OutboxTableSchema and the original "cross-schema joins"
//  reside in db_schema_arch_test.go per Principle 11.)

package architecture_test

import (
	"fmt"
	"go/ast"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// ----------------------------------------------------------------------------
// Test 24: TestArch_NoCrossModuleImports
// ----------------------------------------------------------------------------
//
// Modules NEVER reference each other's domain/app/ports/adapters.
// The integrationevents/ package is the explicit anti-corruption layer
// per Vernon IDDD ch. 13. There is no identity allow-list: what every module shares lives in
// internal/common, on the closed kernel lists.
// An internal/common import must name a package on one of the closed
// kernel lists (kernel_arch_test.go, design §4.9).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoCrossModuleImports(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoCrossModuleImports", checkNoCrossModuleImports)
}

func checkNoCrossModuleImports(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	mods := fxaModules(root)
	if len(mods) == 0 {
		t.Fatal("no modules discovered under internal/ — repo layout drift?")
	}

	forbiddenLayers := []string{"domain", "app", "ports", "adapters", "adapters/db"}

	type violation struct {
		file string
		imp  string
		from string
		to   string
	}
	var violations []violation

	for _, mod := range mods {
		// internal/host is the composition root (what cmd/ was before it moved under internal/): it wires
		// every module's ports, app and adapters by design. Its bridges are policed by bridges_arch_test.go.
		if mod == "host" {
			continue
		}
		modPath := filepath.Join(filepath.Join(root, "internal"), mod)
		fxaWalk(t, ext, modPath, false, func(path string, src []byte) {
			imports := parseImports(t, path, src)
			for _, imp := range imports {
				const prefix = "github.com/leadkart/leadkart-go/internal/"
				if !strings.HasPrefix(imp, prefix) {
					continue
				}
				rest := strings.TrimPrefix(imp, prefix)
				parts := strings.SplitN(rest, "/", 2)
				if len(parts) < 2 {
					continue
				}
				targetMod := parts[0]
				targetRest := parts[1]
				if targetMod == "common" {
					// The shared kernel is a closed list (design §4.9, kernel_arch_test.go).
					if kernelClassOf(targetRest) == "" {
						violations = append(violations, violation{
							file: path,
							imp:  imp,
							from: mod,
							to:   "common/" + targetRest + " (on no kernel list)",
						})
					}
					continue
				}
				if targetMod == mod || targetMod == "architecture" {
					continue
				}
				for _, layer := range forbiddenLayers {
					if targetRest == layer || strings.HasPrefix(targetRest, layer+"/") {
						violations = append(violations, violation{
							file: path,
							imp:  imp,
							from: mod,
							to:   targetMod + "/" + targetRest,
						})
						break
					}
				}
			}
		})
	}

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file), msg: fmt.Sprintf("%s\n  imports private layer of another module: %s\n  (%s → %s)", v.file, v.imp, v.from, v.to)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 25: TestArch_SubscribersInPortsSubscribers
// ----------------------------------------------------------------------------
//
// Subscribers are wired ONLY in internal/<module>/ports/subscribers/.
// Per ADR 0008 + the canonical messaging layout (TDL Watermill course):
// the inbound-port for an integration-event subscriber lives next to
// the inbound-port for HTTP.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_SubscribersInPortsSubscribers(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_SubscribersInPortsSubscribers", checkSubscribersInPortsSubscribers)
}

// walkModuleSub walks internal/<module>/<dir> for every real module (not common/architecture).
func walkModuleSub(t *testing.T, root, ext, dir string, fn func(rel string, src []byte)) {
	t.Helper()
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		mod, rest, ok := internalModuleOf(goModule + rel)
		if !ok || mod == "common" || mod == "architecture" || !under(rest, dir) {
			return
		}
		fn(rel, src)
	})
}

func checkSubscribersInPortsSubscribers(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if strings.Contains("/"+rel, "/ports/subscribers/") {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "AddSubscriber" {
					out = append(out, finding{key: rel, msg: "AddSubscriber outside ports/subscribers/ (ADR 0008)"})
				}
			}
			return true
		})
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 27: TestArch_SubscribersAreIdempotent
// ----------------------------------------------------------------------------
//
// Every subscriber file in internal/<mod>/ports/subscribers/ must
// provide an idempotency mechanism — either:
//
//	(a) wrap the handler with `messaging.IdempotencyMiddleware`, OR
//	(b) the handler body performs a natural-key precheck — calls a
//	    repository `Get*` (or `Find*`) method that returns ErrNotFound
//	    before the create path.
//
// Per Watermill / Brandur outbox-handler best practice: at-least-once
// delivery means duplicate dispatch is the rule. Every subscriber
// must be replay-safe.
//
// Detection accepts ANY of three signals (in order — first match wins):
//
//	(1) explicit `messaging.IdempotencyMiddleware` / Decorator / Wrapper
//	    reference (the universal infra-level guarantee);
//	(2) a `Get*`/`Find*`/`Lookup*`/`Exists*` call inside the file
//	    (inline natural-key precheck);
//	(3) an inline marker comment
//	    `// arch-test:idempotency-via-<mechanism> — <reason>`
//	    — for subscribers whose dedup happens one call-frame down
//	    (the precheck lives in the command they delegate to), in an
//	    infra layer that wraps the whole router, or in the wire layer
//	    (DTO files with no handler logic).
//
// The inline marker is the canon escape valve for the (legitimate)
// case where the heuristic can't see the precheck because the dedup
// lives in a sibling file. Each marker must end `— <reason>` so the
// rationale travels with the code, not with a registry list.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_SubscribersAreIdempotent(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_SubscribersAreIdempotent", checkSubscribersAreIdempotent)
}

func checkSubscribersAreIdempotent(t *testing.T, root, ext string) []finding {
	t.Helper()
	getRE := regexp.MustCompile(`\b(Get|Find|Lookup|Exists)[A-Z]\w*\(`)
	idempMiddlewareRE := regexp.MustCompile(`\bIdempotency(Middleware|Decorator|Wrapper)\b`)
	// Marker must carry a trailing em-dash reason so the rationale lives with the code.
	inlineMarkerRE := regexp.MustCompile(`//\s*arch-test:idempotency-via-[a-z][a-z0-9-]*\s+—\s+\S`)
	var out []finding
	walkModuleSub(t, root, ext, "ports/subscribers", func(rel string, src []byte) {
		if strings.HasSuffix(rel, "/doc.go") {
			return
		}
		text := string(src)
		if idempMiddlewareRE.MatchString(text) || getRE.MatchString(text) || inlineMarkerRE.MatchString(text) {
			return
		}
		out = append(out, finding{key: rel, msg: "no IdempotencyMiddleware wrap + no Get/Find precheck + no inline arch-test marker"})
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 28: TestArch_IntegrationEventsHaveTopicMethod
// ----------------------------------------------------------------------------
//
// Every concrete event struct under internal/<mod>/integrationevents/
// (file ending V<N>.go or matching the canonical event naming) must
// expose a `Topic()` method returning a string — the canonical wire
// alias under the registry. Without Topic() the event cannot be
// registered + routed.
//
// Detection: per module, parse every non-test .go file in
// integrationevents/; collect every exported struct type whose name
// ends in `V<digit>+`; assert a method declaration on (T or *T) named
// `Topic` exists.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_IntegrationEventsHaveTopicMethod(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_IntegrationEventsHaveTopicMethod", checkIntegrationEventsHaveTopicMethod)
}

func checkIntegrationEventsHaveTopicMethod(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	eventNameRE := regexp.MustCompile(`^[A-Z]\w*V\d+$`)
	// Topic() may live on the type directly OR on an embedded marker
	// struct (e.g. platformMarker / tenantMarker). We accept either by
	// also recognising compile-time `var _ TopicProvider = X{}` or by
	// detecting embedded type names that we know declare Topic().
	embeddedTopicProviders := map[string]bool{
		"platformMarker":     true,
		"tenantScopedMarker": true,
		"tenantMarker":       true,
	}

	type violation struct {
		file string
		typ  string
	}
	var violations []violation

	for _, mod := range fxaModules(root) {
		ieDir := filepath.Join(filepath.Join(root, "internal"), mod, "integrationevents")
		types := map[string]ast.Node{} // typeName -> the *ast.StructType for embed inspection
		typesFiles := map[string]string{}
		hasTopic := map[string]bool{}
		typeEmbeds := map[string][]string{}

		fxaWalk(t, ext, ieDir, false, func(path string, src []byte) {
			_, f := parseFile(t, path, src)
			for _, decl := range f.Decls {
				switch d := decl.(type) {
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						ts, ok := spec.(*ast.TypeSpec)
						if !ok {
							continue
						}
						st, ok := ts.Type.(*ast.StructType)
						if !ok {
							continue
						}
						if !eventNameRE.MatchString(ts.Name.Name) {
							continue
						}
						types[ts.Name.Name] = st
						typesFiles[ts.Name.Name] = path
						// Collect embedded type names.
						for _, field := range st.Fields.List {
							if len(field.Names) == 0 { // embedded
								if id, ok := field.Type.(*ast.Ident); ok {
									typeEmbeds[ts.Name.Name] = append(typeEmbeds[ts.Name.Name], id.Name)
								}
							}
						}
					}
				case *ast.FuncDecl:
					if d.Name.Name != "Topic" || d.Recv == nil || len(d.Recv.List) == 0 {
						continue
					}
					rt := d.Recv.List[0].Type
					if star, ok := rt.(*ast.StarExpr); ok {
						rt = star.X
					}
					if id, ok := rt.(*ast.Ident); ok {
						hasTopic[id.Name] = true
					}
				}
			}
		})

		for typ := range types {
			if hasTopic[typ] {
				continue
			}
			// Embedded marker that provides Topic() is acceptable.
			satisfied := false
			for _, emb := range typeEmbeds[typ] {
				if embeddedTopicProviders[emb] || hasTopic[emb] {
					satisfied = true
					break
				}
			}
			if !satisfied {
				violations = append(violations, violation{file: typesFiles[typ], typ: typ})
			}
		}
	}

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file) + ":" + v.typ, msg: fmt.Sprintf("%s — type %s missing Topic() method (direct or via embed)", v.file, v.typ)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 29: TestArch_IntegrationEventsAreTenantScopedOrPlatform
// ----------------------------------------------------------------------------
//
// Every concrete event in internal/<mod>/integrationevents/ must
// implement EXACTLY ONE of the marker interfaces TenantScoped or
// Platform. The marker drives routing + audit-log enrichment.
//
// Per per-module integrationevents/arch_test.go (cross-promoted): the
// rule has been per-module; this fitness function ensures NEW modules
// (CRM, orders, dispatch, etc.) carry the same discipline by walking
// them all from the architecture/ package.
//
// Detection: AST-walk every event struct; require a method named
// `IsTenantScoped` or `IsPlatform` to exist on the type. The per-
// module suite asserts EXCLUSIVE OR via the interface marker; this
// cross-cutting test asserts at-least-one (drift floor).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_IntegrationEventsAreTenantScopedOrPlatform(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_IntegrationEventsAreTenantScopedOrPlatform", checkIntegrationEventsAreTenantScopedOrPlatform)
}

func checkIntegrationEventsAreTenantScopedOrPlatform(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	eventNameRE := regexp.MustCompile(`^[A-Z]\w*V\d+$`)
	// Compile-time assertion regex matches both shapes:
	//   var _ Platform     = TenantRegisteredV1{}
	//   var _ TenantScoped = MembershipCreatedV1{}
	assertionRE := regexp.MustCompile(`\b_\s+(TenantScoped|Platform)\s*=\s*(\*?)([A-Z]\w*V\d+)\b`)

	type violation struct {
		file string
		typ  string
	}
	var violations []violation

	for _, mod := range fxaModules(root) {
		ieDir := filepath.Join(filepath.Join(root, "internal"), mod, "integrationevents")
		types := map[string]bool{}
		typesFiles := map[string]string{}
		hasMarker := map[string]bool{}

		fxaWalk(t, ext, ieDir, false, func(path string, src []byte) {
			_, f := parseFile(t, path, src)
			for _, decl := range f.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok {
					continue
				}
				for _, spec := range gd.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					if _, ok := ts.Type.(*ast.StructType); !ok {
						continue
					}
					if eventNameRE.MatchString(ts.Name.Name) {
						types[ts.Name.Name] = true
						typesFiles[ts.Name.Name] = path
					}
				}
			}
			// Scan textually for compile-time interface assertions.
			for _, m := range assertionRE.FindAllStringSubmatch(string(src), -1) {
				hasMarker[m[3]] = true
			}
		})

		for typ := range types {
			if !hasMarker[typ] {
				violations = append(violations, violation{file: typesFiles[typ], typ: typ})
			}
		}
	}

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file) + ":" + v.typ, msg: fmt.Sprintf("%s — type %s missing var-assert against TenantScoped or Platform", v.file, v.typ)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 30: TestArch_AppPublishesViaOutboxNotBus
// ----------------------------------------------------------------------------
//
// Per ADR 0008: integration events are written to the per-module
// outbox table inside the same tx as the aggregate mutation; a
// separate forwarder polls the outbox and publishes to the bus.
// App-layer code MUST NOT call `Publisher.Publish` or
// `MessagePublisher.Publish` directly — that bypasses the outbox and
// breaks the at-least-once + ordered-by-aggregate guarantees.
//
// Detection: AST-walk app/ files; flag CallExprs with selector name
// `Publish` whose receiver is a watermill-typed publisher.
//
// Heuristic — we accept any `*.Publish(...)` call inside app/ as a
// violation unless allow-listed. False positive: a domain repo named
// `OutboxPublisher` may legitimately expose Publish at the app layer
// when going through the outbox helper.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_AppPublishesViaOutboxNotBus(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_AppPublishesViaOutboxNotBus", checkAppPublishesViaOutboxNotBus)
}

func checkAppPublishesViaOutboxNotBus(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	// Allow-list: app/-layer Publish callers that go through the outbox
	// indirection (the Outbox itself uses .Publish on a wrapped pub).
	allowList := []string{
		// Currently empty — the outbox forwarder lives in adapters/.
	}
	if ext == ".go" {
		requirePathsExist(t, root, "TestArch_AppPublishesViaOutboxNotBus", allowList...)
	}

	type violation struct {
		file string
		line int
	}
	var violations []violation

	for _, mod := range fxaModules(root) {
		appDir := filepath.Join(filepath.Join(root, "internal"), mod, "app")
		fxaWalk(t, ext, appDir, false, func(path string, src []byte) {
			slashPath := pathToSlash(path)
			for _, allowed := range allowList {
				if strings.HasSuffix(slashPath, allowed) {
					return
				}
			}
			imports := parseImports(t, path, src)
			usesWatermill := false
			for _, imp := range imports {
				if strings.HasPrefix(imp, "github.com/ThreeDotsLabs/watermill") {
					usesWatermill = true
					break
				}
			}
			if !usesWatermill {
				return
			}
			fset, f := parseFile(t, path, src)
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := callName(call.Fun)
				if name == "Publish" {
					violations = append(violations, violation{
						file: path,
						line: fset.Position(call.Pos()).Line,
					})
				}
				return true
			})
		})
	}

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file), msg: fmt.Sprintf("%s:%d — .Publish() inside app/ (use the outbox via the repo Add path)", v.file, v.line)})
	}
	return out
}

// ============================================================================
// Principle C deep — Watermill / messaging discipline (5 tests added per the
// comprehensive catalog brief).
// ============================================================================

// ----------------------------------------------------------------------------
// C1: TestArch_TopicNamingConvention
// ----------------------------------------------------------------------------
//
// Every topic string declared via a Topic() method on an integration
// event must follow `<module>.<entity>_<action>.v<N>` (lowercase, no
// PascalCase, explicit version segment). Drift in the topic naming
// surface is a hard-to-roll-back change: subscribers index on the
// exact string. ADR 0008 + messaging.md doctrine.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_TopicNamingConvention(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_TopicNamingConvention", checkTopicNamingConvention)
}

func checkTopicNamingConvention(t *testing.T, root, ext string) []finding {
	t.Helper()
	returnStrRE := regexp.MustCompile(`return\s+"([^"]+)"`)
	topicFuncRE := regexp.MustCompile(`(?s)func\s*\([^)]+\)\s+Topic\(\)\s+string\s*\{([^}]+)\}`)
	canon := regexp.MustCompile(`^[a-z]+\.[a-z][a-z0-9_]*\.v\d+$`)
	var out []finding
	walkModuleSub(t, root, ext, "integrationevents", func(rel string, src []byte) {
		body := stripGoComments(string(src))
		for _, m := range topicFuncRE.FindAllStringSubmatch(body, -1) {
			for _, sm := range returnStrRE.FindAllStringSubmatch(m[1], -1) {
				if !canon.MatchString(sm[1]) {
					out = append(out, finding{key: rel, msg: "topic " + sm[1] + " violates `<module>.<entity>_<action>.v<N>` (ADR 0008)"})
				}
			}
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// C2: TestArch_HandlerNamesConstDefined
// ----------------------------------------------------------------------------
//
// `router.AddSubscriber(name, ...)` / `router.AddNoPublisherHandler(name, ...)`
// — the first arg is the handler dedup key. Inlining the string is a
// footgun: renaming silently re-processes every message because
// `<module>.processed_messages` indexes on the new name.
//
// Predicate: every call's first arg must be a Go identifier
// (`HandlerXxx`), not a string literal.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_HandlerNamesConstDefined(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_HandlerNamesConstDefined", checkHandlerNamesConstDefined)
}

func checkHandlerNamesConstDefined(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	internalRoot := filepath.Join(root, "internal")
	addCallRE := regexp.MustCompile(`router\.(?:AddNoPublisherHandler|AddSubscriber|AddHandler)\(\s*("[^"]*"|\w+)`)

	for _, mod := range fxaModules(root) {
		dir := filepath.Join(internalRoot, mod, "ports", "subscribers")
		fxaWalk(t, ext, dir, false, func(path string, src []byte) {
			body := stripGoComments(string(src))
			for _, m := range addCallRE.FindAllStringSubmatch(body, -1) {
				if strings.HasPrefix(m[1], `"`) {
					out = append(out, finding{key: fxaKey(root, path), msg: pathToSlash(path) + ": " + m[1]})
				}
			}
		})
	}
	return out
}

// ----------------------------------------------------------------------------
// C3: TestArch_SubscribersDontPublish
// ----------------------------------------------------------------------------
//
// Subscriber handlers MUST NOT inline-publish a new event. Saga
// fanout is the outbox + a second subscriber on the parent event —
// inline re-publish skips the outbox + breaks at-least-once
// guarantees + opens up cycles. ThreeDotsLabs "Go Event-Driven"
// pattern.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_SubscribersDontPublish(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_SubscribersDontPublish", checkSubscribersDontPublish)
}

func checkSubscribersDontPublish(t *testing.T, root, ext string) []finding {
	t.Helper()
	pubCallRE := regexp.MustCompile(`\b(?:publisher|bus|pub|forwarder)\.Publish\(`)
	var out []finding
	walkModuleSub(t, root, ext, "ports/subscribers", func(rel string, src []byte) {
		if pubCallRE.MatchString(stripGoComments(string(src))) {
			out = append(out, finding{key: rel, msg: "subscriber inline-publishes; saga fanout must go via outbox + sibling subscriber"})
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// C4: TestArch_OutboxForwarderUsesTxScopePlatform
// ----------------------------------------------------------------------------
//
// The outbox forwarder reads from `<module>.outbox` cross-tenant; it
// MUST run under `pg.TxScopePlatform` (RLS bypassed via schema-owner
// role) otherwise SET LOCAL app.tenant_id makes it see only NULL rows.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_OutboxForwarderUsesTxScopePlatform(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_OutboxForwarderUsesTxScopePlatform", checkOutboxForwarderUsesTxScopePlatform)
}

func checkOutboxForwarderUsesTxScopePlatform(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkModuleSub(t, root, ext, "adapters", func(rel string, src []byte) {
		base := strings.ToLower(filepath.Base(rel))
		body := string(src)
		isOutbox := strings.Contains(base, "outbox_forwarder") ||
			strings.Contains(base, "outbox.go") ||
			(strings.Contains(base, "forwarder") && strings.Contains(body, "outbox"))
		if !isOutbox || strings.Contains(body, "TxScopePlatform") || strings.Contains(body, "arch-test:no-platform-scope") {
			return
		}
		out = append(out, finding{key: rel, msg: "outbox forwarder missing TxScopePlatform; RLS will hide cross-tenant rows"})
	})
	return out
}

// ----------------------------------------------------------------------------
// C5: TestArch_WatermillErrorReturnIsRetry
// ----------------------------------------------------------------------------
//
// Subscriber handler functions return error → Watermill retries.
// There's no "fatal, don't retry" return path. Each `return ... err`
// in a subscriber MUST be accompanied by a `// retry` or `// fatal`
// marker — forces the author's intent to be explicit so retry-storm
// regressions don't slip through review.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_WatermillErrorReturnIsRetry(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_WatermillErrorReturnIsRetry", checkWatermillErrorReturnIsRetry)
}

func checkWatermillErrorReturnIsRetry(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkModuleSub(t, root, ext, "ports/subscribers", func(rel string, src []byte) {
		lines := strings.Split(string(src), "\n")
		inHandler := false
		braceDepth := 0
		for i, ln := range lines {
			if !inHandler {
				if strings.Contains(ln, "*message.Message") && strings.Contains(ln, "error") {
					inHandler = true
					braceDepth = strings.Count(ln, "{") - strings.Count(ln, "}")
				}
				continue
			}
			braceDepth += strings.Count(ln, "{") - strings.Count(ln, "}")
			trimmed := strings.TrimSpace(ln)
			if strings.HasPrefix(trimmed, "return ") &&
				(strings.Contains(trimmed, "err") || strings.Contains(trimmed, "fmt.Errorf")) && trimmed != "return nil" {
				// Marker may sit on the same line OR in the block godoc up to 5 lines above.
				hasMarker := strings.Contains(ln, "// retry") || strings.Contains(ln, "// fatal")
				for j := i - 1; !hasMarker && j >= 0 && j > i-6; j-- {
					hasMarker = strings.Contains(lines[j], "// retry") || strings.Contains(lines[j], "// fatal")
				}
				if !hasMarker {
					out = append(out, finding{key: rel, msg: "line " + itoa(i+1) + ": returns err without // retry or // fatal marker"})
				}
			}
			if braceDepth <= 0 {
				inHandler = false
			}
		}
	})
	return out
}

// helper: small int formatter (avoids strconv import where one symbol is needed).
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := "0123456789"
	var buf []byte
	for n > 0 {
		buf = append([]byte{digits[n%10]}, buf...)
		n /= 10
	}
	return string(buf)
}
