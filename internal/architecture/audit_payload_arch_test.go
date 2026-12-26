package architecture_test

import (
	"go/ast"
	"path/filepath"
	"testing"
)

// The audit feed is returned by the API and holds no credential: a payload is one of the records of
// audit.Record (the compiler refuses any other), and this gate keeps every member of those records a
// declared scalar, so no document, byte string or `any` can carry one in.
func TestArch_AuditPayloadsAreDeclared(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_AuditPayloadsAreDeclared", checkAuditPayloads)
}

func checkAuditPayloads(t *testing.T, root, ext string) []finding {
	t.Helper()
	path := filepath.Join(root, "internal", "common", "audit", "payload"+ext)
	_, file := parseFile(t, path, []byte(mustReadFile(t, path)))
	structs := map[string]*ast.StructType{}
	var records []ast.Expr
	ast.Inspect(file, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok {
			return true
		}
		switch typ := ts.Type.(type) {
		case *ast.StructType:
			structs[ts.Name.Name] = typ
		case *ast.InterfaceType:
			if ts.Name.Name == "Record" {
				for _, m := range typ.Methods.List {
					records = append(records, unionTerms(m.Type)...)
				}
			}
		}
		return false
	})

	var out []finding
	seen := map[string]bool{}
	var walk func(owner string, e ast.Expr)
	walk = func(owner string, e ast.Expr) {
		switch typ := e.(type) {
		case *ast.Ident:
			if typ.Name == "string" || typ.Name == "bool" || typ.Name == "int" {
				return
			}
			st, declared := structs[typ.Name]
			if !declared {
				break
			}
			if seen[typ.Name] {
				return
			}
			seen[typ.Name] = true
			for _, f := range st.Fields.List {
				name := typ.Name
				if len(f.Names) > 0 {
					name += "." + f.Names[0].Name
				}
				walk(name, f.Type)
			}
			return
		case *ast.StarExpr:
			walk(owner, typ.X)
			return
		case *ast.ArrayType:
			walk(owner, typ.Elt)
			return
		case *ast.MapType:
			walk(owner, typ.Key)
			walk(owner, typ.Value)
			return
		}
		out = append(out, finding{
			key: "internal/common/audit:" + owner,
			msg: "an audit payload member must be a string, bool, int or a struct declared in payload.go (pointer, slice or map of those)",
		})
	}
	for _, r := range records {
		walk("Record", r)
	}
	return append(out, vacuous(len(seen), "audit record")...)
}

// unionTerms are the types of a constraint's union, a | b | c.
func unionTerms(e ast.Expr) []ast.Expr {
	if b, ok := e.(*ast.BinaryExpr); ok {
		return append(unionTerms(b.X), unionTerms(b.Y)...)
	}
	return []ast.Expr{e}
}
