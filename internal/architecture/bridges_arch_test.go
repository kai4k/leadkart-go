// bridges_arch_test.go — the rules for cmd/ (design §4.1, C1).
//
// A bridge lives only in cmd/internal/bridges and only converts types: it binds a consumer's
// port to the owner module's query handler. Wiring (cmd/api, cmd/worker, bridges/*_wiring.go)
// constructs and passes in; it holds no SQL and no port implementations. Writes across modules
// happen only in the closed list of seam files, each method of which first proves it runs in
// the caller's transaction.

package architecture_test

import (
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// bridgesDir is the one bridge package.
const bridgesDir = "cmd/internal/bridges"

// writeSeamFiles is the closed list of bridge files that may call another module's
// app/command handler (ADR 0072 and its amendment). Final at Task X4.
var writeSeamFiles = map[string]string{
	"dispatch_shipment.go": "OrderShipper, StockShipper (ADR 0072)",
	"purchase_stock.go":    "PurchaseStock.ReceiveStock, ReturnStock (ADR 0072 amendment)",
}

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
// types, classified non-HTTP common packages and the stdlib (never pgx or database/sql).
func TestArch_BridgesImportOnlyQueriesAndPorts(t *testing.T) {
	t.Parallel()
	runRatchetedGate(t, "TestArch_BridgesImportOnlyQueriesAndPorts", checkBridgesImportOnlyQueriesAndPorts)
}

func checkBridgesImportOnlyQueriesAndPorts(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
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

// sqlLiteralRE matches a string literal that is SQL DML or DDL.
var sqlLiteralRE = regexp.MustCompile(`(?s)^\s*(SELECT\s.*\sFROM\s|INSERT\s+INTO\s|UPDATE\s+\S+\s+SET\s|DELETE\s+FROM\s|WITH\s+\w+\s+AS\s*\(|CREATE\s+(TABLE|INDEX|UNIQUE|SCHEMA|ROLE|EXTENSION|POLICY|FUNCTION|TRIGGER|OR\s+REPLACE)\s|ALTER\s+(TABLE|ROLE|SCHEMA|DEFAULT)\s|DROP\s+(TABLE|INDEX|SCHEMA|ROLE|POLICY)\s|TRUNCATE\s|GRANT\s)`)

// poolFiles build the pool and carry it in hostDeps (Task 0.1 moved the pool out of the
// mains into wire_host.go); they may name *pgxpool.Pool and nothing else of the driver.
var poolFiles = map[string]bool{
	"cmd/api/wire_host.go":    true,
	"cmd/worker/main.go":      true,
	"cmd/worker/wire_host.go": true,
}

// TestArch_CmdHoldsNoSQL fails on a SQL literal in any production file under cmd/ except
// cmd/bootstrap and cmd/migrate (the seed and the migration runner are the database's own
// tools), and on an import of pgx or database/sql outside them, cmd/api/main.go's pool
// construction and the poolFiles.
func TestArch_CmdHoldsNoSQL(t *testing.T) {
	t.Parallel()
	runRatchetedGate(t, "TestArch_CmdHoldsNoSQL", checkCmdHoldsNoSQL)
}

func checkCmdHoldsNoSQL(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "cmd", ext, false, func(rel string, src []byte) {
		if strings.HasPrefix(rel, "cmd/bootstrap/") || strings.HasPrefix(rel, "cmd/migrate/") {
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
			if rel == "cmd/api/main.go" || (imp == "github.com/jackc/pgx/v5/pgxpool" && poolFiles[rel]) {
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
// or an exported method (a port implementation) in cmd/api or cmd/worker: bridges live in
// cmd/internal/bridges.
func TestArch_BridgesLiveInOnePackage(t *testing.T) {
	t.Parallel()
	runRatchetedGate(t, "TestArch_BridgesLiveInOnePackage", checkBridgesLiveInOnePackage)
}

func checkBridgesLiveInOnePackage(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	for _, dir := range []string{"cmd/api", "cmd/worker"} {
		walkSources(t, root, dir, ext, false, func(rel string, src []byte) {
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

// TestArch_CrossModuleWriteSeamsAreClosed fails when a bridge outside the closed seam list
// names another module's app/command handler, and when a seam's exported method does not
// begin by proving it runs in the caller's transaction (pg.RequireTx). It replaces the bridge
// half of TestArch_DispatchStepsJoinTheDispatchTransaction: a seam method with no transaction
// check at all is a finding no ratchet line lists.
func TestArch_CrossModuleWriteSeamsAreClosed(t *testing.T) {
	t.Parallel()
	runRatchetedGate(t, "TestArch_CrossModuleWriteSeamsAreClosed", checkCrossModuleWriteSeamsAreClosed)
}

func checkCrossModuleWriteSeamsAreClosed(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, bridgesDir, ext, false, func(rel string, src []byte) {
		if path.Dir(rel) != bridgesDir || strings.HasSuffix(rel, "_wiring.go") {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		seam := writeSeamFiles[path.Base(rel)] != ""
		if seam {
			out = append(out, seamTxFindings(rel, f)...)
			return
		}
		names := importsByName(f)
		seen := map[string]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || !strings.HasSuffix(sel.Sel.Name, "Handler") {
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
					out = append(out, finding{key: key, msg: "only the closed seam files call another module's app/command"})
				}
			}
			return true
		})
	})
	return out
}

// seamTxFindings checks that every exported method of a seam file begins with pg.RequireTx.
// A method that begins with the older pg.TxFromContext check yields a ":TxFromContext" key;
// one that begins with neither yields ":no-tx-check".
func seamTxFindings(rel string, f *ast.File) []finding {
	var out []finding
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Recv == nil || !fd.Name.IsExported() || fd.Body == nil {
			continue
		}
		name := recvTypeName(fd.Recv) + "." + fd.Name.Name
		first := ""
		if len(fd.Body.List) > 0 {
			ast.Inspect(fd.Body.List[0], func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if pkg, fn := callPkgAndName(call.Fun); pkg == "pg" && (fn == "RequireTx" || fn == "TxFromContext") && first == "" {
						first = fn
					}
				}
				return true
			})
		}
		switch first {
		case "RequireTx":
		case "TxFromContext":
			out = append(out, finding{key: rel + ":" + name + ":TxFromContext", msg: "a seam method begins with pg.RequireTx"})
		default:
			out = append(out, finding{key: rel + ":" + name + ":no-tx-check", msg: "a seam method begins with pg.RequireTx; this one runs outside the caller's transaction"})
		}
	}
	return out
}
