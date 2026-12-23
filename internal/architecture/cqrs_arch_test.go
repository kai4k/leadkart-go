// cqrs_arch_test.go — strict CQRS enforcement.
//
// Query handlers must return read models (Views/DTOs), not domain aggregates.
// Returning an aggregate leaks write internals to the port.

package architecture_test

import (
	"go/ast"
	"strings"
	"testing"
)

// TestArch_QueryHandlersReturnReadModelsNotAggregates asserts that every
// `Handle` method in an `app/query` package returns a read model — never a
// pointer to (or a pagination.Page of) a type from a `*/domain/*` package.
//
// Read models (View structs) live in the query package itself, so they
// have no domain-package qualifier and pass. The write aggregate
// (crmlead.CrmLead, product.Product, ...) lives in domain/ and is banned
// from query-handler return signatures.
//
// Scope: production — query handlers in internal/<mod>/app/query/. Test
// fakes that mirror the write Repository interface legitimately reference
// aggregates and are excluded (non _test.go only).
//
// arch-test:no-synctest — purely-static analysis test.
func TestArch_QueryHandlersReturnReadModelsNotAggregates(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_QueryHandlersReturnReadModelsNotAggregates", checkQueryHandlersReturnReadModels)
}

func checkQueryHandlersReturnReadModels(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	handlers := 0
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if !inModuleLayer(rel, "app") || strings.Split(rel, "/")[3] != "query" {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		// alias → import path, so we can tell whether a selector's package is a domain package.
		aliasToPath := importsByName(f)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || fd.Name.Name != "Handle" || fd.Type.Results == nil {
				continue
			}
			handlers++
			for _, res := range fd.Type.Results.List {
				if typ, bad := returnTypeRefsDomain(res.Type, aliasToPath); bad {
					out = append(out, finding{key: rel + ":" + fd.Name.Name, msg: "Handle returns " + typ + ": project to a *View in the query package; the aggregate must not leak to the port"})
				}
			}
		}
	})
	if handlers == 0 {
		out = append(out, finding{key: "internal", msg: "the gate examined no query Handle method: it is scanning nothing"})
	}
	return out
}

// returnTypeRefsDomain reports whether a return-type expression references a
// */domain/* package, including through *, [], and generic IndexExpr wrappers.
func returnTypeRefsDomain(expr ast.Expr, aliasToPath map[string]string) (string, bool) {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return returnTypeRefsDomain(e.X, aliasToPath)
	case *ast.ArrayType:
		return returnTypeRefsDomain(e.Elt, aliasToPath)
	case *ast.IndexExpr: // Generic[T], e.g. pagination.Page[*product.Product]
		return returnTypeRefsDomain(e.Index, aliasToPath)
	case *ast.SelectorExpr:
		id, ok := e.X.(*ast.Ident)
		if !ok {
			return "", false
		}
		if p, ok := aliasToPath[id.Name]; ok && strings.Contains(p, "/domain/") {
			return id.Name + "." + e.Sel.Name, true
		}
		return "", false
	default:
		return "", false
	}
}
