// events_shape_arch_test.go — one event per fact (design §4.6, I5) and a Registered event on
// both factories of every importable aggregate (design §4.8, I8).

package architecture_test

import (
	"go/ast"
	"path"
	"strings"
	"testing"
)

// TestArch_NoActionDiscriminatorInEvents fails on an event struct with a field named Action
// of a string kind, in internal/*/domain/**/events.go or internal/*/integrationevents: a topic
// that multiplexes facts behind a discriminator is several events in one.
func TestArch_NoActionDiscriminatorInEvents(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoActionDiscriminatorInEvents", checkNoActionDiscriminatorInEvents)
}

func checkNoActionDiscriminatorInEvents(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		_, rest, ok := internalModuleOf(goModule + rel)
		if !ok {
			return
		}
		inDomainEvents := strings.HasPrefix(rest, "domain/") && path.Base(rel) == "events.go"
		if !inDomainEvents && !strings.HasPrefix(rest, "integrationevents/") {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		stringTypes := map[string]bool{"string": true}
		for _, decl := range f.Decls {
			if gd, ok := decl.(*ast.GenDecl); ok {
				for _, spec := range gd.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok {
						if id, ok := ts.Type.(*ast.Ident); ok && id.Name == "string" {
							stringTypes[ts.Name.Name] = true
						}
					}
				}
			}
		}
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
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					continue
				}
				for _, fld := range st.Fields.List {
					id, ok := fld.Type.(*ast.Ident)
					if !ok || !stringTypes[id.Name] {
						continue
					}
					for _, n := range fld.Names {
						if n.Name == "Action" {
							out = append(out, finding{key: rel + ":" + ts.Name.Name, msg: "one event type per fact; an Action discriminator multiplexes several"})
						}
					}
				}
			}
		}
	})
	return out
}

// importableAggregates is the closed list of aggregates a workbook import can create, by
// package directory, with the aggregate's type name.
var importableAggregates = map[string]string{
	"internal/purchase/domain/supplier":        "Supplier",
	"internal/inventory/domain/product":        "Product",
	"internal/inventory/domain/batch":          "Batch",
	"internal/crm/domain/crmlead":              "CrmLead",
	"internal/orders/domain/customeraccount":   "Account",
	"internal/identity/domain/membership":      "Membership",
	"internal/orders/domain/openingreceivable": "OpeningReceivable",
	"internal/purchase/domain/openingpayable":  "OpeningPayable",
}

// TestArch_ImportableAggregatesRecordRegistered fails when an importable aggregate lacks a
// NewImported factory, or when one of its factories (a New* function returning *<Aggregate>)
// does not call record(Registered{…}).
func TestArch_ImportableAggregatesRecordRegistered(t *testing.T) {
	t.Parallel()
	dirs := make([]string, 0, len(importableAggregates))
	for dir := range importableAggregates {
		dirs = append(dirs, dir)
	}
	requirePathsExist(t, repoRoot(t), "TestArch_ImportableAggregatesRecordRegistered", dirs...)
	runGate(t, "TestArch_ImportableAggregatesRecordRegistered", checkImportableAggregatesRecordRegistered)
}

func checkImportableAggregatesRecordRegistered(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	for dir, agg := range importableAggregates {
		factories := map[string]bool{} // name → records Registered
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
				if !ok || fd.Recv != nil || fd.Body == nil || !strings.HasPrefix(fd.Name.Name, "New") || !returnsPointerTo(fd, agg) {
					continue
				}
				factories[fd.Name.Name] = recordsRegistered(fd.Body)
			}
		})
		if _, ok := factories["NewImported"]; !ok {
			out = append(out, finding{key: dir + ":NewImported", msg: "an importable aggregate has a NewImported factory"})
		}
		for name, ok := range factories {
			if !ok {
				out = append(out, finding{key: dir + ":" + name, msg: "a factory of an importable aggregate calls record(Registered{…})"})
			}
		}
	}
	return out
}

// returnsPointerTo reports whether fd's first result is *name.
func returnsPointerTo(fd *ast.FuncDecl, name string) bool {
	if fd.Type.Results == nil || len(fd.Type.Results.List) == 0 {
		return false
	}
	star, ok := fd.Type.Results.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	id, ok := star.X.(*ast.Ident)
	return ok && id.Name == name
}

// recordsRegistered reports whether body calls record(Registered{…}) (as a function or a
// method).
func recordsRegistered(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || callName(call.Fun) != "record" || len(call.Args) == 0 {
			return true
		}
		arg := call.Args[0]
		if u, ok := arg.(*ast.UnaryExpr); ok {
			arg = u.X
		}
		if cl, ok := arg.(*ast.CompositeLit); ok {
			if id, ok := cl.Type.(*ast.Ident); ok && id.Name == "Registered" {
				found = true
			}
		}
		return true
	})
	return found
}
