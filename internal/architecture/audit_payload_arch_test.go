package architecture_test

import (
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The audit feed is returned by the API and holds no credential. A payload is one of the records of
// audit.Record (the compiler refuses any other), and this gate closes what the compiler leaves open
// in package audit: every member of those records is a declared scalar with no marshalling of its
// own, only NewPayload fills a Payload, and every row is inserted by Insert or WriteStrictMany.
func TestArch_AuditPayloadsAreDeclared(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_AuditPayloadsAreDeclared", checkAuditPayloads)
}

const auditDir = "internal/common/audit"

var auditInsertRE = regexp.MustCompile(`(?i)insert\s+into\s+(?:common\.)?audit_log_entry\b[^;]*`)

func checkAuditPayloads(t *testing.T, root, ext string) []finding {
	t.Helper()
	pkgs := typedPackages(t, root, ext, func(dir string) bool { return strings.HasSuffix(dir, "/"+auditDir) })
	var out []finding
	add := func(owner, msg string) {
		out = append(out, finding{key: auditDir + ":" + owner, msg: owner + ": " + msg})
	}
	records := 0
	for _, p := range pkgs {
		if !strings.HasSuffix(p.PkgPath, "/"+auditDir) {
			continue
		}
		scope := p.Types.Scope()
		payload := scope.Lookup("Payload").Type()
		json, _, _ := types.LookupFieldOrMethod(payload, false, p.Types, "json")

		seen := map[*types.Named]bool{}
		var walk func(owner string, typ types.Type)
		walk = func(owner string, typ types.Type) {
			switch u := types.Unalias(typ).(type) {
			case *types.Basic:
				if u.Kind() == types.String || u.Kind() == types.Bool || u.Kind() == types.Int {
					return
				}
			case *types.Pointer:
				walk(owner, u.Elem())
				return
			case *types.Slice:
				walk(owner, u.Elem())
				return
			case *types.Map:
				walk(owner, u.Key())
				walk(owner, u.Elem())
				return
			case *types.Named:
				st, ok := u.Underlying().(*types.Struct)
				if !ok || u.Obj().Pkg() != p.Types {
					break
				}
				if seen[u] {
					return
				}
				seen[u] = true
				name := u.Obj().Name()
				for _, method := range []string{"MarshalJSON", "MarshalText"} {
					if obj, _, _ := types.LookupFieldOrMethod(types.NewPointer(u), true, p.Types, method); obj != nil {
						add(name+"."+method, "an audit record marshals by its declared members, not by a method")
					}
				}
				for f := range st.Fields() {
					walk(name+"."+f.Name(), f.Type())
				}
				return
			}
			add(owner, "an audit payload member must be a string, bool, int or a struct declared in package audit (pointer, slice or map of those)")
		}
		union := scope.Lookup("Record").Type().Underlying().(*types.Interface).EmbeddedType(0).(*types.Union)
		for term := range union.Terms() {
			walk("Record", term.Type())
		}
		records += len(seen)

		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				owner := "package"
				if fd, ok := decl.(*ast.FuncDecl); ok {
					owner = fd.Name.Name
				}
				ast.Inspect(decl, func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.CompositeLit:
						if len(x.Elts) > 0 && types.Identical(p.TypesInfo.TypeOf(x), payload) && owner != "NewPayload" {
							add(owner, "only NewPayload fills a Payload")
						}
					case *ast.CallExpr:
						if tv := p.TypesInfo.Types[x.Fun]; tv.IsType() && types.Identical(tv.Type, payload) {
							add(owner, "only NewPayload fills a Payload")
						}
					case *ast.Ident:
						if p.TypesInfo.Uses[x] == json && !slices.Contains([]string{"NewPayload", "JSON", "String"}, owner) {
							add(owner, "only NewPayload fills a Payload")
						}
					case *ast.BasicLit:
						if x.Kind == token.STRING && auditInsertRE.MatchString(x.Value) && owner != "Insert" && owner != "WriteStrictMany" {
							add(owner, "audit rows are inserted by Insert or WriteStrictMany")
						}
					}
					return true
				})
			}
		}
	}

	// Elsewhere a statement may insert only the fixed empty payload (the test seeds).
	walkProductionGo(t, root, ext, func(rel string, f *ast.File) {
		if strings.HasPrefix(rel, auditDir+"/") {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(lit.Value)
			insert := auditInsertRE.FindString(text)
			// The bare table name is a CopyFrom identifier.
			if err == nil && (text == "audit_log_entry" || strings.Contains(insert, "payload") && !strings.Contains(insert, "'{}'::jsonb")) {
				out = append(out, finding{key: rel, msg: rel + ": writes an audit row itself; use audit.Insert or audit.Writer"})
			}
			return true
		})
	})
	return append(out, vacuous(records, "audit record")...)
}
