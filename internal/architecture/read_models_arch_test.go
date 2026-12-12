// read_models_arch_test.go — query handlers read through read models (design §4.11 M3).
//
// A query handler depends on a …ReadModel interface its own app/query package declares
// (Wild Workouts' TrainingsReadModel), never on a domain Repository: the write model's
// repository is shaped for loading one aggregate to change it, not for answering reads.

package architecture_test

import (
	"go/ast"
	"strings"
	"testing"
)

// TestArch_QueryHandlersReadThroughReadModels fails on a reference to a domain *Repository
// type in a production file under internal/*/app/query.
func TestArch_QueryHandlersReadThroughReadModels(t *testing.T) {
	t.Parallel()
	runRatchetedGate(t, "TestArch_QueryHandlersReadThroughReadModels", checkQueryHandlersReadThroughReadModels)
}

func checkQueryHandlersReadThroughReadModels(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		_, rest, ok := internalModuleOf(goModule + rel)
		if !ok || !under(rest[:max(0, strings.LastIndex(rest, "/"))], "app/query") {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		names := importsByName(f)
		hit := false
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || !strings.HasSuffix(sel.Sel.Name, "Repository") {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); ok {
				if _, r, ok := internalModuleOf(names[x.Name]); ok && under(r, "domain") {
					hit = true
				}
			}
			return true
		})
		if hit {
			out = append(out, finding{key: rel, msg: "a query handler reads through a …ReadModel its app/query package declares, not a domain Repository"})
		}
	})
	return out
}
