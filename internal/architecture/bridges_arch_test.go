// bridges_arch_test.go — the rules for cmd/ (design §4.1, C1).
//
// A bridge lives only in cmd/internal/bridges and only converts types: it binds a consumer's
// port to the owner module's query handler. Wiring (cmd/api, cmd/worker, bridges/*_wiring.go)
// constructs and passes in; it holds no SQL and no port implementations. No bridge runs a
// command: cross-module work is a saga (ADR 0086), gated by TestArch_BridgesCallNoCommand.

package architecture_test

import (
	"bytes"
	"go/ast"
	"go/token"
	"maps"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// bridgesDir is the one bridge package.
const bridgesDir = "cmd/internal/bridges"

// identitySharedKernel is the part of Identity every module may name.
var identitySharedKernel = map[string]bool{
	"domain/tenant":     true,
	"domain/membership": true,
	"domain/permission": true,
	"ports/authn":       true,
}

// isBridgeFile reports whether rel is a bridge (not wiring, not a test).
func isBridgeFile(rel string) bool {
	return path.Dir(rel) == bridgesDir && !strings.HasSuffix(rel, "_wiring.go") && !strings.HasSuffix(rel, "_test.go")
}

// TestArch_BridgesImportOnlyQueriesAndPorts fails when a bridge imports anything but query
// handlers, the ports it satisfies, integration events, the identity shared kernel, domain
// types, classified non-HTTP common packages and the stdlib (never pgx or database/sql), and
// when a bridge uses more of a domain/ or app/command package than its
// published types: a type (a conversion included), a composite literal, a constant or an Err*
// sentinel, never a function (design §4.1: a bridge never calls a domain rule).
func TestArch_BridgesImportOnlyQueriesAndPorts(t *testing.T) {
	t.Parallel()
	for k := range identitySharedKernel {
		requirePathsExist(t, repoRoot(t), "TestArch_BridgesImportOnlyQueriesAndPorts", "internal/identity/"+k)
	}
	runGate(t, "TestArch_BridgesImportOnlyQueriesAndPorts", checkBridgesImportOnlyQueriesAndPorts)
}

func checkBridgesImportOnlyQueriesAndPorts(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	decls := map[string]map[string]string{}
	walkSources(t, root, bridgesDir, ext, false, func(rel string, src []byte) {
		if !isBridgeFile(rel) {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		for _, imp := range importPaths(f) {
			if why := bridgeImportRefused(imp); why != "" {
				out = append(out, finding{key: rel + ":" + imp, msg: why})
			}
		}
		out = append(out, bridgeRuleUseFindings(t, root, ext, rel, f, decls)...)
	})
	return out
}

// bridgeImportRefused explains why a bridge may not import imp, or returns "".
func bridgeImportRefused(imp string) string {
	switch {
	case imp == "database/sql" || strings.HasPrefix(imp, "github.com/jackc/pgx"):
		return "a bridge holds no database access"
	case isStdlib(imp):
		return ""
	case !strings.HasPrefix(imp, goModule):
		return ""
	case strings.HasPrefix(imp, goModule+"cmd/internal/"):
		return ""
	}
	if cp, ok := commonPackageOf(imp); ok {
		switch kernelClassOf(cp) {
		case "":
			return "common/" + cp + " is on no kernel list"
		case "ports-only":
			return "common/" + cp + " is a ports-only helper"
		}
		return ""
	}
	mod, rest, ok := internalModuleOf(imp)
	if !ok {
		return "a bridge imports only internal modules, the kernel and cmd/internal"
	}
	switch {
	case under(rest, "app/query"), under(rest, "app/command"), under(rest, "integrationevents"):
		return ""
	case mod == "identity" && identitySharedKernel[rest]:
		return ""
	case under(rest, "domain"):
		return "" // types and Err* sentinels only
	}
	return "a bridge never imports " + mod + "/" + rest + " (adapters, ports, app roots, app/permissions)"
}

// under reports whether rest is dir or inside it.
func under(rest, dir string) bool {
	return rest == dir || strings.HasPrefix(rest, dir+"/")
}

// sqlLiteralRE matches a string literal that is SQL DML or DDL, in any case (a recursive CTE included).
var sqlLiteralRE = regexp.MustCompile(`(?is)^\s*(SELECT\s.*\sFROM\s|INSERT\s+INTO\s|UPDATE\s+\S+\s+SET\s|DELETE\s+FROM\s|WITH\s+(RECURSIVE\s+)?\w+(\s*\([^)]*\))?\s+AS\s*\(|CREATE\s+(TABLE|INDEX|UNIQUE|SCHEMA|ROLE|EXTENSION|POLICY|FUNCTION|TRIGGER|OR\s+REPLACE)\s|ALTER\s+(TABLE|ROLE|SCHEMA|DEFAULT)\s|DROP\s+(TABLE|INDEX|SCHEMA|ROLE|POLICY)\s|TRUNCATE\s|GRANT\s)`)

// poolFiles build the pool and carry it in hostDeps (Task 0.1 moved the pool out of the
// mains into wire_host.go); they may name *pgxpool.Pool and nothing else of the driver.
// arch-relaxation: TestArch_CmdHoldsNoSQL | The files that build the pool may import pgxpool and nothing else of the driver (ADR 0085); cmd/bootstrap and cmd/migrate are exempt wholesale.
var poolFiles = map[string]bool{
	"cmd/api/wire_host.go":    true,
	"cmd/worker/main.go":      true,
	"cmd/worker/wire_host.go": true,
}

// TestArch_CmdHoldsNoSQL fails on a SQL literal in any production file under cmd/ except
// cmd/bootstrap (the seed is the database's own tool), and on an import of pgx or database/sql
// outside cmd/bootstrap, cmd/migrate (the migration runner names the driver; its SQL lives in
// the migrations) and the poolFiles' pgxpool.
func TestArch_CmdHoldsNoSQL(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_CmdHoldsNoSQL", checkCmdHoldsNoSQL)
}

func checkCmdHoldsNoSQL(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "cmd", ext, false, func(rel string, src []byte) {
		if strings.HasPrefix(rel, "cmd/bootstrap/") {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		for _, imp := range importPaths(f) {
			if imp != "database/sql" && !strings.HasPrefix(imp, "github.com/jackc/pgx") {
				continue
			}
			if strings.HasPrefix(rel, "cmd/migrate/") || (imp == "github.com/jackc/pgx/v5/pgxpool" && poolFiles[rel]) {
				continue
			}
			out = append(out, finding{key: rel + ":" + imp, msg: "cmd holds no database access; the owner module's adapter does"})
		}
		sql := false
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			if s, err := strconv.Unquote(lit.Value); err == nil && sqlLiteralRE.MatchString(s) {
				sql = true
			}
			return true
		})
		if sql {
			out = append(out, finding{key: rel + ":sql", msg: "cmd holds no SQL; the owner module serves the read as a query handler"})
		}
	})
	return out
}

// TestArch_BridgesLiveInOnePackage fails on a `var _ <internal pkg>.<Iface> = …` assertion
// or an exported method (a port implementation) in cmd/api, cmd/worker or a bridges/*_wiring.go
// file: bridges live in cmd/internal/bridges, in its bridge files.
func TestArch_BridgesLiveInOnePackage(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_BridgesLiveInOnePackage", checkBridgesLiveInOnePackage)
}

func checkBridgesLiveInOnePackage(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	for _, dir := range []string{"cmd/api", "cmd/worker", bridgesDir} {
		walkSources(t, root, dir, ext, false, func(rel string, src []byte) {
			if dir == bridgesDir && (path.Dir(rel) != bridgesDir || !strings.HasSuffix(rel, "_wiring.go")) {
				return // a bridge file holds the port implementations
			}
			f := parseSource(t, rel, src)
			if f == nil {
				return
			}
			names := importsByName(f)
			seen := map[string]bool{}
			add := func(key, msg string) {
				if !seen[key] {
					seen[key] = true
					out = append(out, finding{key: key, msg: msg})
				}
			}
			for _, decl := range f.Decls {
				switch d := decl.(type) {
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						vs, ok := spec.(*ast.ValueSpec)
						if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "_" || vs.Type == nil {
							continue
						}
						if sel, ok := vs.Type.(*ast.SelectorExpr); ok {
							if x, ok := sel.X.(*ast.Ident); ok && strings.HasPrefix(names[x.Name], goModule+"internal/") {
								add(rel+":var _ "+x.Name+"."+sel.Sel.Name, "a port implementation is a bridge; it lives in cmd/internal/bridges")
							}
						}
					}
				case *ast.FuncDecl:
					if d.Recv == nil || !d.Name.IsExported() {
						continue
					}
					add(rel+":"+recvTypeName(d.Recv), "an exported method in wiring implements a port; move the type to cmd/internal/bridges")
				}
			}
		})
	}
	return out
}

// recvTypeName returns the receiver's type name.
func recvTypeName(recv *ast.FieldList) string {
	if recv == nil || len(recv.List) == 0 {
		return ""
	}
	x := recv.List[0].Type
	if s, ok := x.(*ast.StarExpr); ok {
		x = s.X
	}
	switch v := x.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.IndexExpr:
		if id, ok := v.X.(*ast.Ident); ok {
			return id.Name
		}
	case *ast.IndexListExpr:
		if id, ok := v.X.(*ast.Ident); ok {
			return id.Name
		}
	}
	return "?"
}

// TestArch_BridgesCallNoCommand is the strict gate that no module's command runs from another
// module (ADR 0086; cross-module work is a saga). It fails when a bridge names any module's
// app/command handler or command type, when a bridge holds an event handler (a subscriber runs its
// module's command), when a bridge imports internal/common/pg (a bridge joins no transaction), and
// when wiring (cmd/api, cmd/worker and bridges/*_wiring.go) runs a command or hands one, however
// wrapped, to a bridge (constructing one with its New*Handler is wiring's job), or calls any Handle
// but an HTTP route's.
// It has no list and no relaxation: the negative fixture proves it can fail, and the
// repo holds no finding.
//
// Known limit: the gate is name-based (go/types over these packages costs ~45 s each), so it traces
// a value only within one function. A bridge holding a primitive-only func (no event, command or
// handler type in its signature) that an owner-module adapter fills by running a subscriber it got
// from a helper is not traced. The backstop is review: such an adapter is new code in the owner
// module, against ADR 0086.
func TestArch_BridgesCallNoCommand(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_BridgesCallNoCommand", checkBridgesCallNoCommand)
}

func checkBridgesCallNoCommand(t *testing.T, root, ext string) []finding {
	t.Helper()
	// The bridges are the types and constructors of the bridge files; the wiring files declare the wiring's own helpers.
	bridgeDecls := declaredNamesWhere(t, root, ext, bridgesDir, func(rel string) bool { return !strings.HasSuffix(rel, "_wiring.go") })
	argTypes := map[string]map[string]bool{}
	var out []finding
	for _, dir := range []string{"cmd/api", "cmd/worker"} {
		walkSources(t, root, dir, ext, false, func(rel string, src []byte) {
			if f := parseSource(t, rel, src); f != nil {
				out = append(out, wiringRunsCommandFindings(rel, src, f, bridgeDecls)...)
			}
		})
	}
	walkSources(t, root, bridgesDir, ext, false, func(rel string, src []byte) {
		if path.Dir(rel) != bridgesDir {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		if strings.HasSuffix(rel, "_wiring.go") {
			out = append(out, wiringRunsCommandFindings(rel, src, f, bridgeDecls)...)
			return
		}
		names := importsByName(f)
		seen := map[string]bool{}
		for _, imp := range importPaths(f) {
			if imp == goModule+"internal/common/pg" || strings.HasPrefix(imp, goModule+"internal/common/pg/") {
				out = append(out, finding{key: rel + ":" + imp, msg: "a bridge never imports common/pg: it joins no transaction"})
			}
		}
		for _, im := range f.Imports {
			if imp := strings.Trim(im.Path.Value, `"`); im.Name != nil && im.Name.Name == "." {
				if _, rest, ok := internalModuleOf(imp); ok && under(rest, "app/command") {
					out = append(out, finding{key: rel + ":dot:" + imp, msg: "a bridge never dot-imports an app/command package: it would hide the command names it uses"})
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			x, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			if _, rest, ok := internalModuleOf(names[x.Name]); ok && under(rest, "app/command") {
				if !strings.HasSuffix(sel.Sel.Name, "Handler") && !strings.HasSuffix(sel.Sel.Name, "Command") && !handleArgTypes(t, root, ext, strings.TrimPrefix(names[x.Name], goModule), argTypes)[sel.Sel.Name] {
					return true
				}
				key := rel + ":" + x.Name + "." + sel.Sel.Name
				if !seen[key] {
					seen[key] = true
					out = append(out, finding{key: key, msg: "a bridge never names a module's app/command handler or command type; cross-module work is a saga (ADR 0086)"})
				}
			}
			return true
		})
		out = append(out, bridgeEventHandlerFindings(rel, f, names)...)
	})
	return out
}

// watermillCQRS is the package of watermill's event and command handler types.
const watermillCQRS = "github.com/ThreeDotsLabs/watermill/components/cqrs"

// bridgeEventHandlerFindings flags, in a bridge file, every event handler the bridge could hold and call: a
// watermill cqrs handler type, or any func type with a subscriber's signature, func(context.Context, E) error,
// where E is any (interface{}) or a module's integration event (an interface method of any name included). A
// subscriber runs its own module's command, so a bridge that calls one runs that command; a bridge binds queries
// and ports, never subscribers (ADR 0086). However a subscriber's Handle travels to a bridge, the bridge must
// spell one of these to hold it: its imports cannot name a module's ports or app (TestArch_BridgesImportOnlyQueriesAndPorts).
func bridgeEventHandlerFindings(rel string, f *ast.File, names map[string]string) []finding {
	const msg = "a bridge never holds an event handler: a subscriber runs its module's command, and a bridge binds queries and ports only (ADR 0086)"
	pkgOf := func(e ast.Expr) string {
		if sel, ok := e.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok {
				return names[id.Name]
			}
		}
		return ""
	}
	// eventType renders the event a Handle takes ("" when it is no event: a query, say).
	eventType := func(e ast.Expr) string {
		if it, ok := e.(*ast.InterfaceType); ok && len(it.Methods.List) == 0 {
			return "any"
		}
		if id, ok := e.(*ast.Ident); ok && id.Name == "any" {
			return "any"
		}
		x := e
		if s, ok := x.(*ast.StarExpr); ok {
			x = s.X
		}
		if _, rest, ok := internalModuleOf(pkgOf(x)); ok && under(rest, "integrationevents") {
			return exprString(e)
		}
		return ""
	}
	var out []finding
	seen := map[string]bool{}
	add := func(key string) {
		if !seen[key] {
			seen[key] = true
			out = append(out, finding{key: key, msg: msg})
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.SelectorExpr:
			if pkgOf(v) == watermillCQRS && strings.Contains(v.Sel.Name, "Handler") {
				add(rel + ":" + exprString(v))
			}
		case *ast.FuncType: // a field, parameter, result, named type, interface method, literal or the bridge's own signature
			if v.Results == nil || len(v.Results.List) != 1 || len(v.Results.List[0].Names) > 1 {
				return true
			}
			if res, ok := v.Results.List[0].Type.(*ast.Ident); !ok || res.Name != "error" {
				return true
			}
			var params []ast.Expr
			for _, p := range v.Params.List {
				for range max(1, len(p.Names)) {
					params = append(params, p.Type)
				}
			}
			if len(params) != 2 || pkgOf(params[0]) != "context" || params[0].(*ast.SelectorExpr).Sel.Name != "Context" {
				return true
			}
			if ev := eventType(params[1]); ev != "" {
				add(rel + ":event-handler:func(" + ev + ")")
			}
		}
		return true
	})
	return out
}

// handleArgTypes are the type names the Handle methods of the production files of package dir take after
// the context: the commands (and their parts) a handler runs, whatever their names end in. Cached per dir.
func handleArgTypes(t *testing.T, root, ext, dir string, cache map[string]map[string]bool) map[string]bool {
	t.Helper()
	if got, ok := cache[dir]; ok {
		return got
	}
	out := map[string]bool{}
	walkSources(t, root, dir, ext, false, func(rel string, src []byte) {
		if path.Dir(rel) != dir {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || fd.Name.Name != "Handle" || len(fd.Type.Params.List) < 2 {
				continue
			}
			for _, p := range fd.Type.Params.List[1:] {
				typ := p.Type
				if s, ok := typ.(*ast.StarExpr); ok {
					typ = s.X
				}
				if id, ok := typ.(*ast.Ident); ok {
					out[id.Name] = true
				}
			}
		}
	})
	cache[dir] = out
	return out
}

// wiringScope is what a function (with the package level) holds: the names and fields bound to a command
// handler, the names bound to a bridge value, and the names and fields bound to a value built around a command
// handler (carried).
type wiringScope struct{ held, bridge, fields, carries, carriedFields map[string]bool }

func newWiringScope() wiringScope {
	return wiringScope{held: map[string]bool{}, bridge: map[string]bool{}, fields: map[string]bool{}, carries: map[string]bool{}, carriedFields: map[string]bool{}}
}

func (s wiringScope) clone() wiringScope {
	return wiringScope{held: maps.Clone(s.held), bridge: maps.Clone(s.bridge), fields: maps.Clone(s.fields), carries: maps.Clone(s.carries), carriedFields: maps.Clone(s.carriedFields)}
}

// wiringRunsCommandFindings flags, in a wiring file, a command handler that runs or leaves wiring's hands:
//   - a .Handle call, or a .Handle method value, on an app/command handler: a receiver reached through an
//     Application's Commands, or a name bound to one in the same function (a parameter or variable of a command
//     package's *Handler type, or a value built by its New*Handler, a *Handler literal, taken from Commands or
//     copied from a held name), or a struct field of such a type;
//   - a command handler (or an Application's Commands) passed, at any depth of the arguments and whatever wraps
//     it (its own module's subscriber or helper included), to a bridge's constructor or literal, or assigned to a
//     field of a bridge value; so too a name or field bound to such a wrapped value, or its Handle method value;
//   - any other .Handle call whose first argument is not a string literal (an HTTP route pattern): whatever the
//     receiver, wiring runs no handler or subscriber.
//
// A bridge is a name of the bridges package; inside it, only a type or New* function the package declares.
// Constructing a handler is wiring; running one is a write, and a cross-module write is a saga (ADR 0086).
func wiringRunsCommandFindings(rel string, src []byte, f *ast.File, bridgeDecls map[string]string) []finding {
	names := importsByName(f)
	isCommandPkg := func(x ast.Expr) bool {
		id, ok := x.(*ast.Ident)
		if !ok {
			return false
		}
		_, rest, ok := internalModuleOf(names[id.Name])
		return ok && under(rest, "app/command")
	}
	// handlerType reports a command package's *Handler type, through pointers.
	handlerType := func(e ast.Expr) bool {
		for {
			s, ok := e.(*ast.StarExpr)
			if !ok {
				break
			}
			e = s.X
		}
		sel, ok := e.(*ast.SelectorExpr)
		return ok && isCommandPkg(sel.X) && strings.HasSuffix(sel.Sel.Name, "Handler")
	}
	// handlerValue reports a command handler built here: New*Handler(...) or a *Handler literal, maybe behind &,
	// or a value taken from an Application's Commands.
	handlerValue := func(e ast.Expr) bool {
		if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
			e = u.X
		}
		if throughCommands(e) {
			return true
		}
		switch v := e.(type) {
		case *ast.CallExpr:
			sel, ok := v.Fun.(*ast.SelectorExpr)
			return ok && isCommandPkg(sel.X) && strings.HasPrefix(sel.Sel.Name, "New") && strings.HasSuffix(sel.Sel.Name, "Handler")
		case *ast.CompositeLit:
			return v.Type != nil && handlerType(v.Type)
		}
		return false
	}
	// toBridges reports a callee or literal type that is a bridge.
	inBridges := path.Dir(rel) == bridgesDir
	toBridges := func(e ast.Expr) bool {
		switch v := e.(type) {
		case *ast.SelectorExpr:
			id, ok := v.X.(*ast.Ident)
			return ok && names[id.Name] == goModule+bridgesDir
		case *ast.Ident:
			kind := bridgeDecls[v.Name]
			return inBridges && (kind == "type" || (kind == "func" && strings.HasPrefix(strings.ToLower(v.Name), "new")))
		}
		return false
	}
	// bridgeValue reports a bridge built here: a literal of a bridge type, or a call of a bridge constructor.
	bridgeValue := func(e ast.Expr) bool {
		if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
			e = u.X
		}
		switch v := e.(type) {
		case *ast.CallExpr:
			return toBridges(v.Fun)
		case *ast.CompositeLit:
			return v.Type != nil && toBridges(v.Type)
		}
		return false
	}
	// Struct fields of a handler type are held by name wherever they are selected; every other name is held in
	// the function that binds it (or at package level).
	fieldHeld := map[string]bool{}
	isField := map[*ast.Field]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if st, ok := n.(*ast.StructType); ok {
			for _, fl := range st.Fields.List {
				isField[fl] = true
				if fl.Type != nil && handlerType(fl.Type) {
					for _, nm := range fl.Names {
						fieldHeld[nm.Name] = true
					}
				}
			}
		}
		return true
	})
	// holds reports a command handler (or an Application's Commands) in e: built or taken from Commands, a held
	// name, a held struct field, or a member reached through a held name.
	holds := func(e ast.Expr, sc wiringScope) bool {
		if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
			e = u.X
		}
		if handlerValue(e) || sc.held[rootName(e)] {
			return true
		}
		sel, ok := e.(*ast.SelectorExpr)
		return ok && (fieldHeld[sel.Sel.Name] || sc.fields[sel.Sel.Name])
	}
	// carried reports a value built around a command handler (a subscriber, a wrapper, an Application built with
	// one), or its Handle method value: whoever holds it runs the command. A member reached through it (an
	// Application's query handler, say) is not carried.
	var carried func(e ast.Expr, sc wiringScope) bool
	carried = func(e ast.Expr, sc wiringScope) bool {
		switch v := e.(type) {
		case *ast.UnaryExpr:
			return v.Op == token.AND && carried(v.X, sc)
		case *ast.Ident:
			return sc.carries[v.Name]
		case *ast.SelectorExpr:
			return sc.carriedFields[v.Sel.Name] || (v.Sel.Name == "Handle" && carried(v.X, sc))
		}
		return false
	}
	// holdsDeep reports a command handler anywhere in e, whatever wraps it (a call into the handler's own module
	// included: its subscriber or helper runs the command for whoever holds the result), or a carried value. A
	// selector chain is judged whole, so a query reached through a carried Application is no command.
	holdsDeep := func(e ast.Expr, sc wiringScope) bool {
		found := false
		ast.Inspect(e, func(n ast.Node) bool {
			x, ok := n.(ast.Expr)
			if !ok || found {
				return !found
			}
			if rootName(x) == "" {
				found = holds(x, sc) || carried(x, sc)
				return !found
			}
			for p := x; p != nil; {
				if holds(p, sc) {
					found = true
				}
				sel, ok := p.(*ast.SelectorExpr)
				if !ok {
					break
				}
				p = sel.X
			}
			found = found || carried(x, sc)
			return false
		})
		return found
	}
	collect := func(root ast.Node, sc wiringScope) {
		ast.Inspect(root, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.Field:
				if !isField[v] && v.Type != nil && handlerType(v.Type) {
					for _, nm := range v.Names {
						sc.held[nm.Name] = true
					}
				}
				if t := v.Type; !isField[v] && t != nil {
					if s, ok := t.(*ast.StarExpr); ok {
						t = s.X
					}
					if toBridges(t) {
						for _, nm := range v.Names {
							sc.bridge[nm.Name] = true
						}
					}
				}
			case *ast.ValueSpec:
				for i, nm := range v.Names {
					switch {
					case (v.Type != nil && handlerType(v.Type)) || (i < len(v.Values) && holds(v.Values[i], sc)):
						sc.held[nm.Name] = true
					case i < len(v.Values) && holdsDeep(v.Values[i], sc):
						sc.carries[nm.Name] = true
					}
					if (v.Type != nil && toBridges(v.Type)) || (i < len(v.Values) && bridgeValue(v.Values[i])) {
						sc.bridge[nm.Name] = true
					}
				}
			case *ast.AssignStmt:
				for i, rhs := range v.Rhs {
					if i >= len(v.Lhs) {
						continue
					}
					sel, toField := v.Lhs[i].(*ast.SelectorExpr)
					switch {
					case holds(rhs, sc) && toField:
						sc.fields[sel.Sel.Name] = true // a handler stored in a field: held under the field's name in this function
					case holds(rhs, sc):
						sc.held[lastName(v.Lhs[i])] = true
					case holdsDeep(rhs, sc) && toField:
						sc.carriedFields[sel.Sel.Name] = true
					case holdsDeep(rhs, sc):
						sc.carries[lastName(v.Lhs[i])] = true
					}
					if bridgeValue(rhs) {
						sc.bridge[lastName(v.Lhs[i])] = true
					}
				}
			}
			return true
		})
		delete(sc.held, "") // an assignment target with no name (an index, a call) holds nothing
		delete(sc.bridge, "")
		delete(sc.fields, "")
		delete(sc.carries, "")
		delete(sc.carriedFields, "")
	}
	var out []finding
	seen := map[string]bool{}
	// add records the first finding of a key, with its line: a key such as <complex>.Handle(...) names no line.
	add := func(at ast.Node, key, msg string) {
		if !seen[key] {
			seen[key] = true
			out = append(out, finding{key: key, msg: "line " + strconv.Itoa(lineAt(f, src, at.Pos())) + ": " + msg})
		}
	}
	consts := stringConsts(f)
	const (
		runs   = "wiring constructs command handlers and never runs one; a cross-module write is a saga (ADR 0086)"
		handed = "a command handler is never handed to a bridge: a bridge binds queries only (ADR 0086)"
	)
	called := map[ast.Expr]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			called[call.Fun] = true
		}
		return true
	})
	pkg := newWiringScope()
	for _, decl := range f.Decls {
		if g, ok := decl.(*ast.GenDecl); ok {
			collect(g, pkg)
		}
	}
	for _, decl := range f.Decls {
		sc := pkg.clone()
		collect(decl, sc)
		ast.Inspect(decl, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.SelectorExpr:
				if v.Sel.Name != "Handle" || (!throughCommands(v.X) && !holds(v.X, sc)) {
					return true
				}
				if called[v] {
					add(v, rel+":"+exprString(v.X)+".Handle", runs)
				} else {
					add(v, rel+":"+exprString(v.X)+".Handle:value", runs+": a Handle method value runs it wherever it is called")
				}
			case *ast.CallExpr:
				if toBridges(v.Fun) && slices.ContainsFunc(v.Args, func(a ast.Expr) bool { return holdsDeep(a, sc) }) {
					add(v, rel+":"+exprString(v.Fun)+"(command)", handed)
				}
				// Whatever the receiver, wiring calls no Handle but an HTTP route's (a route pattern first): a handler or
				// subscriber that reached this code untraced (a helper's return value) runs from no wiring code either.
				if sel, ok := v.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Handle" && !throughCommands(sel.X) && !holds(sel.X, sc) {
					if len(v.Args) == 0 || !routePattern(v.Args[0], consts) {
						add(v, rel+":"+exprString(sel.X)+".Handle(...)", "wiring runs no handler: its only Handle calls are HTTP routes, with a route pattern first (a string literal, a + concatenation with one, or a string const of the file); a subscriber runs from the router, a query call belongs in a bridge file, and a job runs from the scheduler (ADR 0086)")
					}
				}
			case *ast.CompositeLit:
				if v.Type == nil || !toBridges(v.Type) {
					return true
				}
				for _, el := range v.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						el = kv.Value
					}
					if holdsDeep(el, sc) {
						add(el, rel+":"+exprString(v.Type)+"{command}", handed)
					}
				}
			case *ast.AssignStmt:
				for i, lhs := range v.Lhs {
					if sel, ok := lhs.(*ast.SelectorExpr); ok && i < len(v.Rhs) && sc.bridge[rootName(sel)] && holdsDeep(v.Rhs[i], sc) {
						add(v, rel+":"+exprString(sel)+"=command", handed)
					}
				}
			}
			return true
		})
	}
	return out
}

// routePattern reports an HTTP route pattern: a string literal, a + concatenation with a pattern
// operand, or a name in consts (the string consts the file declares).
func routePattern(e ast.Expr, consts map[string]bool) bool {
	switch v := e.(type) {
	case *ast.BasicLit:
		return v.Kind == token.STRING
	case *ast.Ident:
		return consts[v.Name]
	case *ast.ParenExpr:
		return routePattern(v.X, consts)
	case *ast.BinaryExpr:
		if v.Op != token.ADD {
			return false
		}
		return routePattern(v.X, consts) || routePattern(v.Y, consts)
	}
	return false
}

// stringConsts returns the package-level consts of f whose value is a route pattern (a string literal, or
// built from one and the consts declared before it).
func stringConsts(f *ast.File) map[string]bool {
	out := map[string]bool{}
	for _, decl := range f.Decls {
		g, ok := decl.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, spec := range g.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, nm := range vs.Names {
				if i < len(vs.Values) && routePattern(vs.Values[i], out) {
					out[nm.Name] = true
				}
			}
		}
	}
	return out
}

// lineAt is the 1-based line of pos in src, the source f was parsed from.
func lineAt(f *ast.File, src []byte, pos token.Pos) int {
	off := int(pos - f.FileStart)
	if off < 0 || off > len(src) {
		return 0
	}
	return 1 + bytes.Count(src[:off], []byte("\n"))
}

// rootName is the first identifier of a selector chain ("" otherwise).
func rootName(e ast.Expr) string {
	for {
		switch v := e.(type) {
		case *ast.Ident:
			return v.Name
		case *ast.SelectorExpr:
			e = v.X
		default:
			return ""
		}
	}
}

// lastName is the last name of an identifier or a selector chain ("" otherwise).
func lastName(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return v.Sel.Name
	}
	return ""
}

// throughCommands reports a selector chain that passes through an Application's Commands.
func throughCommands(e ast.Expr) bool {
	for {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		if sel.Sel.Name == "Commands" {
			return true
		}
		e = sel.X
	}
}

// bridgeRuleUseFindings flags every name a bridge uses from a domain/ or app/command package (the
// identity shared kernel aside) that is a function or a non-Err* variable of that package: a bridge
// converts types and calls query handlers, it never runs a domain or command rule. decls caches each
// package's declared names (package dir -> name -> "type" | "func" | "const" | "var").
func bridgeRuleUseFindings(t *testing.T, root, ext, rel string, f *ast.File, decls map[string]map[string]string) []finding {
	t.Helper()
	names := importsByName(f)
	var out []finding
	seen := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		imp := names[x.Name]
		mod, rest, ok := internalModuleOf(imp)
		if !ok || (mod == "identity" && identitySharedKernel[rest]) || (!under(rest, "domain") && !under(rest, "app/command")) {
			return true
		}
		dir := strings.TrimPrefix(imp, goModule)
		if decls[dir] == nil {
			decls[dir] = declaredNames(t, root, ext, dir)
		}
		switch kind := decls[dir][sel.Sel.Name]; {
		case kind == "type", kind == "const", kind == "var" && strings.HasPrefix(sel.Sel.Name, "Err"):
			return true
		case kind == "":
			return true // not declared in the package's own files (a generated or embedded name): no verdict
		}
		key := rel + ":" + x.Name + "." + sel.Sel.Name
		if !seen[key] {
			seen[key] = true
			out = append(out, finding{key: key, msg: "a bridge uses only the published types of " + mod + "/" + rest + "; it never calls a domain or command rule"})
		}
		return true
	})
	return out
}

// declaredNames are the top-level names the production files of package dir declare, by kind.
func declaredNames(t *testing.T, root, ext, dir string) map[string]string {
	t.Helper()
	return declaredNamesWhere(t, root, ext, dir, func(string) bool { return true })
}

// declaredNamesWhere is declaredNames over the files keep accepts.
func declaredNamesWhere(t *testing.T, root, ext, dir string, keep func(rel string) bool) map[string]string {
	t.Helper()
	out := map[string]string{}
	walkSources(t, root, dir, ext, false, func(rel string, src []byte) {
		if path.Dir(rel) != dir || !keep(rel) {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					out[d.Name.Name] = "func"
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						out[s.Name.Name] = "type"
					case *ast.ValueSpec:
						kind := "var"
						if d.Tok == token.CONST {
							kind = "const"
						}
						for _, nm := range s.Names {
							out[nm.Name] = kind
						}
					}
				}
			}
		}
	})
	return out
}

// TestArch_TransactorPoolIsForTheCompositionRoot fails on a call of `.Pool()` in a production file
// under internal/ outside the pg package (which defines it) and pgtest, and in a bridge file of
// cmd/internal/bridges (one not named *_wiring.go): pg.Transactor.Pool hands the pool to a
// composition-root builder (cmd wiring, the bridge builders in *_wiring.go), never to a module or a
// bridge.
func TestArch_TransactorPoolIsForTheCompositionRoot(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_TransactorPoolIsForTheCompositionRoot", checkTransactorPoolIsForTheCompositionRoot)
}

func checkTransactorPoolIsForTheCompositionRoot(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	visit := func(rel string, src []byte) {
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && len(c.Args) == 0 {
				if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Pool" {
					out = append(out, finding{key: rel, msg: "calls .Pool() on line " + strconv.Itoa(lineAt(f, src, c.Pos())) +
						": the pool is for the composition root (cmd wiring, bridges/*_wiring.go), not a module or a bridge"})
					return false
				}
			}
			return true
		})
	}
	// Every production source, integration-tagged and generated ones included.
	for _, sub := range []string{"internal", bridgesDir} {
		walkFilesByExt(t, filepath.Join(root, filepath.FromSlash(sub)), ext, func(p string, src []byte) {
			relPath, err := filepath.Rel(root, p)
			if err != nil {
				t.Fatal(err)
			}
			rel := strings.TrimSuffix(filepath.ToSlash(relPath), ext) + ".go"
			switch {
			case strings.HasSuffix(rel, "_test.go"), strings.HasPrefix(rel, "internal/common/pg/"), strings.HasPrefix(rel, "internal/common/pgtest/"):
			case strings.HasPrefix(rel, bridgesDir+"/") && strings.HasSuffix(rel, "_wiring.go"):
			default:
				visit(rel, src)
			}
		})
	}
	return out
}
