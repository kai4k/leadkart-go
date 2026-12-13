// bridges_arch_test.go — the rules for cmd/ (design §4.1, C1).
//
// A bridge lives only in cmd/internal/bridges and only converts types: it binds a consumer's
// port to the owner module's query handler. Wiring (cmd/api, cmd/worker, bridges/*_wiring.go)
// constructs and passes in; it holds no SQL and no port implementations. No bridge runs a
// command: cross-module work is a saga (ADR 0086), gated by TestArch_BridgesCallNoCommand.

package architecture_test

import (
	"go/ast"
	"go/token"
	"io/fs"
	"os"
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
	runRatchetedGate(t, "TestArch_BridgesImportOnlyQueriesAndPorts", checkBridgesImportOnlyQueriesAndPorts)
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
	runRatchetedGate(t, "TestArch_CmdHoldsNoSQL", checkCmdHoldsNoSQL)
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
	runRatchetedGate(t, "TestArch_BridgesLiveInOnePackage", checkBridgesLiveInOnePackage)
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
// app/command *Handler, when a bridge imports internal/common/pg (a bridge joins no
// transaction), and when wiring (cmd/api, cmd/worker and bridges/*_wiring.go) runs a command
// (a .Handle call on a command handler: constructing one with its New*Handler is wiring's job).
// It has no list, no ratchet and no relaxation: the negative fixture proves it can fail, and the
// repo holds no finding.
func TestArch_BridgesCallNoCommand(t *testing.T) {
	t.Parallel()
	t.Run("negative_fixture_fails", func(t *testing.T) {
		assertFixtureFindings(t, "TestArch_BridgesCallNoCommand", checkBridgesCallNoCommand)
	})
	for _, f := range checkBridgesCallNoCommand(t, repoRoot(t), ".go") {
		t.Errorf("%s: %s", f.key, f.msg)
	}
}

func checkBridgesCallNoCommand(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	for _, dir := range []string{"cmd/api", "cmd/worker"} {
		walkSources(t, root, dir, ext, false, func(rel string, src []byte) {
			if f := parseSource(t, rel, src); f != nil {
				out = append(out, wiringRunsCommandFindings(rel, f)...)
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
			out = append(out, wiringRunsCommandFindings(rel, f)...)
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
			if !ok || (!strings.HasSuffix(sel.Sel.Name, "Handler") && !strings.HasSuffix(sel.Sel.Name, "Command")) {
				return true
			}
			x, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			if _, rest, ok := internalModuleOf(names[x.Name]); ok && under(rest, "app/command") {
				key := rel + ":" + x.Name + "." + sel.Sel.Name
				if !seen[key] {
					seen[key] = true
					out = append(out, finding{key: key, msg: "a bridge never names a module's app/command handler or command type; cross-module work is a saga (ADR 0086)"})
				}
			}
			return true
		})
	})
	return out
}

// wiringRunsCommandFindings flags every .Handle call in a wiring file on an app/command handler: a
// receiver reached through an Application's Commands, or a name the file binds to a command handler
// (a field, parameter or variable of a command package's *Handler type, or a value built by its
// New*Handler or a *Handler literal). Constructing a handler is wiring; running one is a write, and
// a cross-module write is a saga (ADR 0086).
func wiringRunsCommandFindings(rel string, f *ast.File) []finding {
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
	// handlerValue reports a command handler built here: New*Handler(...) or a *Handler literal, maybe behind &.
	handlerValue := func(e ast.Expr) bool {
		if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
			e = u.X
		}
		if throughCommands(e) {
			return true // a value taken from an Application's Commands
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
	held := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.Field:
			if v.Type != nil && handlerType(v.Type) {
				for _, nm := range v.Names {
					held[nm.Name] = true
				}
			}
		case *ast.ValueSpec:
			for i, nm := range v.Names {
				if (v.Type != nil && handlerType(v.Type)) || (i < len(v.Values) && handlerValue(v.Values[i])) {
					held[nm.Name] = true
				}
			}
		case *ast.AssignStmt:
			for i, rhs := range v.Rhs {
				if i < len(v.Lhs) && handlerValue(rhs) {
					held[lastName(v.Lhs[i])] = true
				}
			}
		}
		return true
	})
	delete(held, "") // an assignment target with no name (an index, a call) holds nothing
	// isCommand reports a command handler (or an Application's Commands) the file holds: a value taken
	// through Commands, a held name, or a member reached through a held name.
	isCommand := func(e ast.Expr) bool {
		if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
			e = u.X
		}
		return handlerValue(e) || held[lastName(e)] || held[rootName(e)]
	}
	// toBridges reports a callee or literal type that is a bridge: a name of the bridges package, or a bare
	// name inside it.
	inBridges := path.Dir(rel) == bridgesDir
	toBridges := func(e ast.Expr) bool {
		switch v := e.(type) {
		case *ast.SelectorExpr:
			id, ok := v.X.(*ast.Ident)
			return ok && names[id.Name] == goModule+bridgesDir
		case *ast.Ident:
			return inBridges
		}
		return false
	}
	var out []finding
	seen := map[string]bool{}
	add := func(key, msg string) {
		if !seen[key] {
			seen[key] = true
			out = append(out, finding{key: key, msg: msg})
		}
	}
	const runs = "wiring constructs command handlers and never runs one; a cross-module write is a saga (ADR 0086)"
	called := map[ast.Expr]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			called[call.Fun] = true
		}
		return true
	})
	ast.Inspect(f, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.SelectorExpr:
			if v.Sel.Name != "Handle" || (!throughCommands(v.X) && !held[lastName(v.X)] && !held[rootName(v.X)]) {
				return true
			}
			if called[v] {
				add(rel+":"+exprString(v.X)+".Handle", runs)
			} else {
				add(rel+":"+exprString(v.X)+".Handle:value", runs+": a Handle method value runs it wherever it is called")
			}
		case *ast.CallExpr:
			if toBridges(v.Fun) && slices.ContainsFunc(v.Args, isCommand) {
				add(rel+":"+exprString(v.Fun)+"(command)", "a command handler is never handed to a bridge: a bridge binds queries only (ADR 0086)")
			}
		case *ast.CompositeLit:
			if v.Type == nil || !toBridges(v.Type) {
				return true
			}
			for _, el := range v.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					el = kv.Value
				}
				if isCommand(el) {
					add(rel+":"+exprString(v.Type)+"{command}", "a command handler is never handed to a bridge: a bridge binds queries only (ADR 0086)")
				}
			}
		}
		return true
	})
	return out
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
	out := map[string]string{}
	walkSources(t, root, dir, ext, false, func(rel string, src []byte) {
		if path.Dir(rel) != dir {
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
// under internal/ outside the pg package (which defines it) and pgtest: pg.Transactor.Pool hands the
// pool to a composition-root builder (cmd wiring, the bridge builders), never to a module.
// arch-test:no-negative-fixture (RED proof: add `tx.Pool()` to any module file and this test fails on it)
func TestArch_TransactorPoolIsForTheCompositionRoot(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "internal/common/pg/") || strings.HasPrefix(rel, "internal/common/pgtest/") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && len(c.Args) == 0 {
				if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Pool" {
					t.Errorf("%s calls .Pool(): the pool is for the composition root (cmd), not a module", rel)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
