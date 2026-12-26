// event_registration_arch_test.go: the released-schema gate reflects over each module's Catalogue(),
// so an event missing its register line could change its wire shape unnoticed.

package architecture_test

import (
	"go/ast"
	"path"
	"strings"
	"testing"
)

// TestArch_EveryIntegrationEventIsRegistered: every type with a Topic method in an integrationevents
// package is passed to register.
func TestArch_EveryIntegrationEventIsRegistered(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_EveryIntegrationEventIsRegistered", unregisteredEvents)
}

func unregisteredEvents(t *testing.T, root, ext string) []finding {
	events, registered := map[string]bool{}, map[string]bool{}
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		dir := path.Dir(rel)
		if path.Base(dir) != "integrationevents" {
			return
		}
		ast.Inspect(parseSource(t, rel, src), func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncDecl:
				if x.Recv != nil && x.Name.Name == "Topic" {
					events[dir+":"+strings.TrimPrefix(exprText(x.Recv.List[0].Type), "*")] = true
				}
			case *ast.CallExpr:
				if fn, ok := x.Fun.(*ast.Ident); ok && fn.Name == "register" && len(x.Args) == 1 {
					if lit, ok := x.Args[0].(*ast.CompositeLit); ok {
						registered[dir+":"+exprText(lit.Type)] = true
					}
				}
			}
			return true
		})
	})
	out := vacuous(len(events), "integration events")
	for key := range events {
		if !registered[key] {
			out = append(out, finding{key: key, msg: key + " has a Topic but no register call: its wire shape is pinned by nothing"})
		}
	}
	return out
}
