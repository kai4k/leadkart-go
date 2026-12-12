// clock_arch_test.go — the clock is injected (design §4.11 M2).
//
// Ports take `now func() time.Time` from the composition root, so a test can pin the time.
// A constructor panics on a nil clock rather than quietly defaulting to time.Now: a silent
// default is how a handler ends up on the wall clock in a test that meant to pin it.

package architecture_test

import (
	"go/ast"
	"go/token"
	"testing"
)

// TestArch_NoTimeNowInPorts fails on any reference to time.Now in a production file under
// internal/*/ports.
func TestArch_NoTimeNowInPorts(t *testing.T) {
	t.Parallel()
	runRatchetedGate(t, "TestArch_NoTimeNowInPorts", checkNoTimeNowInPorts)
}

func checkNoTimeNowInPorts(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		mod, rest, ok := internalModuleOf(goModule + rel)
		if !ok || mod == "common" || !under(rest, "ports") {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		if refersToTimeNow(f, f) {
			out = append(out, finding{key: rel, msg: "ports take now func() time.Time from the composition root"})
		}
	})
	return out
}

// refersToTimeNow reports whether n mentions time.Now (called or as a value), resolving the
// time import's local name in f.
func refersToTimeNow(f *ast.File, n ast.Node) bool {
	timeName := ""
	for name, p := range importsByName(f) {
		if p == "time" {
			timeName = name
		}
	}
	if timeName == "" {
		return false
	}
	found := false
	ast.Inspect(n, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Now" {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == timeName {
				found = true
			}
		}
		return !found
	})
	return found
}

// TestArch_NoNilNowDefault fails on `if X == nil { X = time.Now }` (or a body that otherwise
// assigns time.Now to the nil-checked name) in a production file under internal/.
func TestArch_NoNilNowDefault(t *testing.T) {
	t.Parallel()
	runRatchetedGate(t, "TestArch_NoNilNowDefault", checkNoNilNowDefault)
}

func checkNoNilNowDefault(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		hit := false
		ast.Inspect(f, func(n ast.Node) bool {
			ifs, ok := n.(*ast.IfStmt)
			if !ok {
				return true
			}
			be, ok := ifs.Cond.(*ast.BinaryExpr)
			if !ok || be.Op != token.EQL {
				return true
			}
			if nilID, ok := be.Y.(*ast.Ident); !ok || nilID.Name != "nil" {
				return true
			}
			checked := exprString(be.X)
			for _, st := range ifs.Body.List {
				as, ok := st.(*ast.AssignStmt)
				if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 || exprString(as.Lhs[0]) != checked {
					continue
				}
				if refersToTimeNow(f, as.Rhs[0]) {
					hit = true
				}
			}
			return true
		})
		if hit {
			out = append(out, finding{key: rel, msg: "a nil clock panics in the constructor; it never defaults to time.Now"})
		}
	})
	return out
}
