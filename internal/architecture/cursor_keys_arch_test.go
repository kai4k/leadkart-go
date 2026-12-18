// cursor_keys_arch_test.go — every bound list key (pagination/lists.go) has a decode site and a mint site, of one scope.
//
// A cursor is bound to its list's key and scope ([pagination.Binding]); the list's HTTP port decodes it and its reader or query mints it, in different
// files. A mint that names another list's key (or another scope) opens nowhere: page 2 is a 400 in production while every unit test that seals its own
// cursor stays green. The round-trip tests (pagination/bindtest) hold that for the lists a handler-level fake can stand for; this gate holds, for every
// key, the two halves it can see in the source: a key is named by a port (the decode) and by at least one production file outside the ports and
// outside the test packages (the mint), and every Bind* call that names it uses one scope constructor.
//
// What it cannot see: a key named by two production files (a swap at one still finds the other: inventory products is named in its adapter and its
// query), a key passed to a helper that binds it (purchase pageOf, crm historyRequest, identity listKey variables, query.ApprovalsList, pg.KeysetPage:
// the key is named at the call, which counts as a mint, but the helper's scope is not checked), and a wrong tenant or person variable at a mint. Those
// halves are held by the round trips (pagination/bindtest, the query tests that decode the cursor a page issued, the readers' integration tests).
//
// arch-test:no-synctest — purely static AST analysis; no goroutines, no time-bound, no DB.
// arch-test:no-negative-fixture — the recorded RED is the mutation: swapping the mint key of one list for another's (inventory product movements) fails it.

package architecture_test

import (
	"go/ast"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Scope: production — the keys are named by production code; a test that seals its own cursor names a key too and would hide a key no production file mints.
func TestArch_EveryListKeyHasADecodeSiteAndAMintSite(t *testing.T) {
	t.Parallel()
	keys := listKeyConstants(t)
	require.NotEmpty(t, keys)
	ports, mints := map[string]bool{}, map[string]bool{}
	scopes := map[string]map[string]bool{}
	walkGoFiles(t, internalDir(t), false, func(path string, src []byte) {
		slash := pathToSlash(path)
		if strings.Contains(slash, "/common/pagination/") || inTestPackage(slash) {
			return // an in-memory fake (…test/) is no mint of production: it names a key its own way, and would hide a production mint that does not
		}
		_, f := parseFile(t, path, src)
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				if key, ok := listKeyOf(x); ok {
					// the decode is the port's, or a command's that walks a list's pages itself (the bulk transfers read the lists they move)
					if strings.Contains(slash, "/ports/") || strings.Contains(slash, "/app/command/") {
						ports[key] = true
					} else {
						mints[key] = true
					}
				}
			case *ast.CallExpr:
				fn, ok := x.Fun.(*ast.SelectorExpr)
				if !ok || len(x.Args) == 0 || !strings.HasPrefix(fn.Sel.Name, "Bind") {
					return true
				}
				if arg, ok := x.Args[0].(*ast.SelectorExpr); ok {
					if key, ok := listKeyOf(arg); ok {
						if scopes[key] == nil {
							scopes[key] = map[string]bool{}
						}
						scopes[key][fn.Sel.Name] = true
					}
				}
			}
			return true
		})
	})
	for _, key := range keys {
		if _, ok := decodedThroughAHelper[key]; ok {
			ports[key] = true
		}
		if !ports[key] {
			t.Errorf("pagination.%s is named by no port: nothing decodes the cursors it mints", key)
		}
		if !mints[key] {
			t.Errorf("pagination.%s is named by nothing outside the ports: nothing mints the cursors its port decodes", key)
		}
		if len(scopes[key]) > 1 {
			t.Errorf("pagination.%s is bound with more than one scope constructor (%v): a cursor minted under one is refused by the other", key, scopeNames(scopes[key]))
		}
	}
}

// decodedThroughAHelper are the keys a port names through the function that picks them (the approvals endpoint's two boxes are two lists), the
// function's file kept here so the exception is as narrow as it reads.
var decodedThroughAHelper = map[string]string{
	"ListOrdersApprovalsToDecide": "orders/ports/approvals_http.go decodes under query.ApprovalsList(box)",
	"ListOrdersApprovalsMine":     "orders/ports/approvals_http.go decodes under query.ApprovalsList(box)",
}

// inTestPackage is a path under a package of fakes and helpers (calllogtest, membershiptest, platformtest, ...): a directory whose name ends in "test".
func inTestPackage(slash string) bool {
	if _, rel, ok := strings.Cut(slash, "/internal/"); ok { // the checkout's own directories are no package of fakes
		slash = rel
	}
	for _, seg := range strings.Split(filepath.ToSlash(filepath.Dir(slash)), "/") {
		if strings.HasSuffix(seg, "test") {
			return true
		}
	}
	return false
}

func scopeNames(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// listKeyOf is the name of a lists.go constant a `pagination.ListX` selector names.
func listKeyOf(s *ast.SelectorExpr) (string, bool) {
	id, ok := s.X.(*ast.Ident)
	if !ok || id.Name != "pagination" || !strings.HasPrefix(s.Sel.Name, "List") {
		return "", false
	}
	return s.Sel.Name, true
}

// listKeyConstants are the constants of pagination/lists.go.
func listKeyConstants(t *testing.T) []string {
	t.Helper()
	path := filepath.Join(internalDir(t), "common", "pagination", "lists.go")
	var out []string
	walkGoFiles(t, filepath.Dir(path), false, func(p string, src []byte) {
		if filepath.Base(p) != "lists.go" {
			return
		}
		_, f := parseFile(t, p, src)
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, s := range gd.Specs {
				if vs, ok := s.(*ast.ValueSpec); ok {
					for _, n := range vs.Names {
						out = append(out, n.Name)
					}
				}
			}
		}
	})
	return out
}
