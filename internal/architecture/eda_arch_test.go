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
	"go/token"
	"go/types"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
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
// Cqrs handlers are built only in internal/<module>/ports/subscribers/ (ADR 0008), and only
// messaging.Router registers a handler: Router.AddCqrsHandler is what gives every handler its
// dedup, retry, audit and dead-letter middleware, so a direct registration has none of them.
// Scope: production — test files and test-support packages (they import "testing") are not judged.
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

// walkProductionGo parses every production file under internal/ and cmd/.
func walkProductionGo(t *testing.T, root, ext string, fn func(rel string, f *ast.File)) (examined int) {
	t.Helper()
	for _, sub := range []string{"internal", "cmd"} {
		// Tests included in the walk so internal/host, the composition root, is judged too.
		walkSources(t, root, sub, ext, true, func(rel string, src []byte) {
			if strings.HasSuffix(rel, "_test"+ext) {
				return
			}
			f := parseSource(t, rel, src)
			if f == nil {
				return
			}
			for _, im := range f.Imports {
				if im.Path.Value == `"testing"` {
					return
				}
			}
			examined++
			fn(rel, f)
		})
	}
	return examined
}

const (
	cqrsPath    = "github.com/ThreeDotsLabs/watermill/components/cqrs"
	messagePath = "github.com/ThreeDotsLabs/watermill/message"
)

// cqrsConstructor returns the name of a New…Handler call into watermill's cqrs
// package, whatever f imports it as, or "".
func cqrsConstructor(f *ast.File, call *ast.CallExpr) string {
	local := ""
	for _, imp := range f.Imports {
		if strings.Trim(imp.Path.Value, `"`) != cqrsPath {
			continue
		}
		local = "cqrs"
		if imp.Name != nil {
			local = imp.Name.Name
		}
	}
	fun := call.Fun
	if ix, ok := fun.(*ast.IndexExpr); ok {
		fun = ix.X
	}
	var name *ast.Ident
	switch x := fun.(type) {
	case *ast.Ident: // dot import
		if local == "." {
			name = x
		}
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok && pkg.Name == local {
			name = x.Sel
		}
	}
	if name == nil || !strings.HasPrefix(name.Name, "New") || !strings.HasSuffix(name.Name, "Handler") {
		return ""
	}
	return name.Name
}

func checkSubscribersInPortsSubscribers(t *testing.T, root, ext string) []finding {
	t.Helper()
	registrations := map[string]bool{
		"AddSubscriber": true, "AddHandler": true, "AddHandlers": true, "AddHandlersGroup": true,
		"AddConsumerHandler": true, "AddNoPublisherHandler": true,
	}
	var out []finding
	examined := walkProductionGo(t, root, ext, func(rel string, f *ast.File) {
		if strings.HasPrefix(rel, "internal/common/messaging/") {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if name := cqrsConstructor(f, call); name != "" && !strings.Contains("/"+rel, "/ports/subscribers/") {
				out = append(out, finding{key: rel, msg: "cqrs." + name + " outside ports/subscribers/ (ADR 0008)"})
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && registrations[sel.Sel.Name] {
				out = append(out, finding{key: rel, msg: sel.Sel.Name + " registers a handler without the router's middleware: use messaging.Router.AddCqrsHandler"})
			}
			return true
		})
	})
	return append(out, vacuous(examined, "production Go file")...)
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
// A cqrs handler's name is its inbox dedup key: renaming it reprocesses every message. So the
// name is a constant declared in the handler's package, never a literal or a computed string.
// Scope: production — test files and test-support packages are not judged.
func TestArch_HandlerNamesConstDefined(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_HandlerNamesConstDefined", checkHandlerNamesConstDefined)
}

func checkHandlerNamesConstDefined(t *testing.T, root, ext string) []finding {
	t.Helper()
	consts := map[string]bool{} // "<dir>.<name>"
	type use struct{ rel, arg, key string }
	var uses []use
	examined := walkProductionGo(t, root, ext, func(rel string, f *ast.File) {
		dir := path.Dir(rel)
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.GenDecl:
				if n.Tok != token.CONST {
					return true
				}
				for _, spec := range n.Specs {
					for _, id := range spec.(*ast.ValueSpec).Names {
						consts[dir+"."+id.Name] = true
					}
				}
			case *ast.CallExpr:
				// The group constructor takes no name.
				if name := cqrsConstructor(f, n); name == "" || strings.HasPrefix(name, "NewGroup") || len(n.Args) == 0 {
					return true
				}
				arg := types.ExprString(n.Args[0])
				uses = append(uses, use{rel: rel, arg: arg, key: dir + "." + arg})
			}
			return true
		})
	})
	var out []finding
	for _, u := range uses {
		if !consts[u.key] {
			out = append(out, finding{key: u.rel + ":" + u.arg, msg: "handler name " + u.arg + " is not a constant of this package"})
		}
	}
	return append(out, vacuous(examined, "production Go file")...)
}

// ----------------------------------------------------------------------------
// C3: TestArch_SubscribersDontPublish
// ----------------------------------------------------------------------------
//
// Subscriber handlers MUST NOT publish. Saga fanout is the outbox plus a second subscriber on
// the parent event: an inline publish skips the outbox and breaks at-least-once delivery.
//
// A subscriber publishes when it calls anything named Publish, declares a value of a publishing
// type, or statically reaches (through any number of module functions) a method of one. A
// publishing type implements watermill's message.Publisher or is a library struct holding one
// (cqrs.EventBus, cqrs.CommandBus). A call through a module interface is followed into every module
// type that implements it. messaging.PublishOutbox, the transactional outbox, is the one publish a
// subscriber may reach; a function value handed in by the composition root is not followed.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_SubscribersDontPublish(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_SubscribersDontPublish", checkSubscribersDontPublish)
}

func checkSubscribersDontPublish(t *testing.T, root, ext string) []finding {
	t.Helper()
	pkgs := typedPackages(t, root, ext, nil)
	type body struct {
		node ast.Node
		info *types.Info
	}
	bodies := map[string]body{} // types.Func.FullName -> its module declaration
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				if fd, ok := decl.(*ast.FuncDecl); ok && fd.Body != nil {
					if fn, ok := p.TypesInfo.Defs[fd.Name].(*types.Func); ok {
						bodies[fn.FullName()] = body{node: fd.Body, info: p.TypesInfo}
					}
				}
			}
		}
	}
	outbox := goModule + "internal/common/messaging.PublishOutbox"
	implementations := moduleImplementations(pkgs)
	var out []finding
	examined := 0
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			rel := fxaKey(root, p.Fset.Position(f.Pos()).Filename)
			if !strings.Contains("/"+rel, "/ports/subscribers/") {
				continue
			}
			examined++
			publishes := ""
			ast.Inspect(f, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CallExpr:
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Publish" {
						publishes = "calls Publish"
					}
				case *ast.Ident:
					if v, ok := p.TypesInfo.Defs[x].(*types.Var); ok && isPublishingType(v.Type()) {
						publishes = "holds a publisher (" + x.Name + ")"
					}
				}
				return true
			})
			queue, seen := []body{{node: f, info: p.TypesInfo}}, map[string]bool{}
			for len(queue) > 0 && publishes == "" {
				next := queue[0]
				queue = queue[1:]
				ast.Inspect(next.node, func(n ast.Node) bool {
					id, ok := n.(*ast.Ident)
					if !ok {
						return true
					}
					fn, ok := next.info.Uses[id].(*types.Func)
					if !ok {
						return true
					}
					for _, target := range append(implementations(fn), fn) {
						target = target.Origin()
						name := target.FullName()
						if recv := target.Signature().Recv(); recv != nil && target.Name() != "Close" && isPublishingType(recv.Type()) {
							publishes = "reaches " + name
						}
						if b, ok := bodies[name]; ok && !seen[name] && name != outbox {
							seen[name] = true
							queue = append(queue, b)
						}
					}
					return true
				})
			}
			if publishes != "" {
				out = append(out, finding{key: rel, msg: rel + ": subscriber " + publishes + "; saga fanout goes via the outbox and a sibling subscriber"})
			}
		}
	}
	return append(out, vacuous(examined, "subscriber file")...)
}

// isPublishingType reports whether t, or what it points to, is a watermill
// message.Publisher or a struct outside this module that holds one.
// moduleImplementations answers, for a method of a module interface, that method of every module type
// that implements the interface; nil for any other function.
func moduleImplementations(pkgs []*packages.Package) func(*types.Func) []*types.Func {
	var named []*types.Named
	for _, p := range pkgs {
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			if tn, ok := scope.Lookup(name).(*types.TypeName); ok && !tn.IsAlias() {
				if n, ok := tn.Type().(*types.Named); ok && !types.IsInterface(n) {
					named = append(named, n)
				}
			}
		}
	}
	return func(fn *types.Func) []*types.Func {
		recv := fn.Signature().Recv()
		if recv == nil || fn.Pkg() == nil || !strings.HasPrefix(fn.Pkg().Path(), goModule) {
			return nil
		}
		iface, ok := recv.Type().Underlying().(*types.Interface)
		if !ok {
			return nil
		}
		var out []*types.Func
		for _, n := range named {
			ptr := types.NewPointer(n)
			// An uninstantiated generic type has no method set to compare: the method name alone counts.
			if n.TypeParams().Len() == 0 && !types.Implements(ptr, iface) {
				continue
			}
			obj, _, _ := types.LookupFieldOrMethod(ptr, true, fn.Pkg(), fn.Name())
			if m, ok := obj.(*types.Func); ok {
				out = append(out, m)
			}
		}
		return out
	}
}

func isPublishingType(t types.Type) bool {
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	if isMessagePublisher(t) {
		return true
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Pkg() == nil || strings.HasPrefix(named.Obj().Pkg().Path(), goModule) {
		return false
	}
	st, ok := named.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := range st.NumFields() {
		if isMessagePublisher(st.Field(i).Type()) {
			return true
		}
	}
	return false
}

// isMessagePublisher reports whether t has message.Publisher's Publish method.
func isMessagePublisher(t types.Type) bool {
	obj, _, _ := types.LookupFieldOrMethod(t, true, nil, "Publish")
	fn, ok := obj.(*types.Func)
	if !ok || !fn.Signature().Variadic() || fn.Signature().Params().Len() != 2 {
		return false
	}
	return fn.Signature().Params().At(1).Type().String() == "[]*"+messagePath+".Message"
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
