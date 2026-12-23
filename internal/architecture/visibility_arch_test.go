// visibility_arch_test.go — Go's analog of ".NET handlers internal by
// default". Go has no `internal` access modifier on declarations; the
// idiom is "unexported unless used across package boundaries", backed by
// the internal/ directory for module-level encapsulation. An exported
// symbol with zero cross-package use is a gratuitous export — widen-the-
// surface-for-nothing — and should be lowercased.
//
// This gate targets the packages where leaked helpers actually hide:
// app/command, app/query, and adapters (the generated db/ subpkg is
// skipped). It flags exported FREE FUNCTIONS (not methods, not New*
// constructors, not types — those are the legitimate API surface) that no
// file OUTSIDE their own package references as `.Name(`.
//
// The textual `.Name(` usage scan deliberately over-counts (a like-named
// method on any type reads as "used"), so the gate errs toward NOT
// flagging — false negatives, never false positives. A symbol exported for
// reflection or passed as a value (no call paren) can carry
// `// arch-test:exported-for-wiring` to opt out.
//
// Scope: production — only production exports are candidates (collected with
// includeTests=false); an exported helper used solely by tests is not a
// surface leak worth lowercasing. The usage scan in pass 2 DOES include
// tests, so a test-only consumer still counts as legitimate external use.
//
// arch-test:no-synctest — purely-static AST + text analysis.
package architecture_test

import (
	"fmt"
	"go/ast"
	"path"
	"strings"
	"testing"
)

func TestArch_NoGratuitousExports(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoGratuitousExports", checkNoGratuitousExports)
}

func checkNoGratuitousExports(t *testing.T, root, ext string) []finding {
	t.Helper()
	const optOut = "arch-test:exported-for-wiring"

	type candidate struct {
		name string
		file string
		dir  string
	}
	var candidates []candidate

	isTargetPkg := func(slash string) bool {
		return strings.Contains(slash, "/app/command/") ||
			strings.Contains(slash, "/app/query/") ||
			(strings.Contains(slash, "/adapters/") && !strings.Contains(slash, "/adapters/db/"))
	}

	// Pass 1 — collect exported free-function candidates.
	examined := 0
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if !isTargetPkg(rel) {
			return
		}
		examined++
		_, f := parseFile(t, rel, src)
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil { // methods are part of a type's surface
				continue
			}
			if !fn.Name.IsExported() || strings.HasPrefix(fn.Name.Name, "New") {
				continue
			}
			if fn.Doc != nil && strings.Contains(fn.Doc.Text(), optOut) {
				continue
			}
			candidates = append(candidates, candidate{name: fn.Name.Name, file: rel, dir: path.Dir(rel)})
		}
	})
	if examined == 0 {
		return vacuous(examined, "app/command, app/query or adapters file")
	}

	// Pass 2 — for each candidate name, which package dirs reference it as
	// `.Name(`? Scan all of internal/ AND cmd/ (incl. tests — a test using
	// the symbol is legitimate external use). Generated files are skipped.
	usedFromDir := make(map[string]map[string]bool, len(candidates))
	for _, c := range candidates {
		usedFromDir[c.name] = map[string]bool{}
	}
	scan := func(rel string, src []byte) {
		dir := path.Dir(rel)
		text := string(src)
		for name := range usedFromDir {
			if strings.Contains(text, "."+name+"(") {
				usedFromDir[name][dir] = true
			}
		}
	}
	walkSources(t, root, "internal", ext, true, scan)
	walkSources(t, root, "cmd", ext, true, scan)

	var out []finding
	for _, c := range candidates {
		external := false
		for dir := range usedFromDir[c.name] {
			if dir != c.dir {
				external = true
				break
			}
		}
		if !external {
			out = append(out, finding{key: c.file + ":" + c.name, msg: fmt.Sprintf("func %s is used only within its own package — unexport it, or mark `// %s`", c.name, optOut)})
		}
	}
	return out
}
