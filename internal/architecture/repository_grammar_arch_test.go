// repository_grammar_arch_test.go — the closed method grammar of domain repositories (design
// §4.10, I7; tdl_canon.md §3).

package architecture_test

import (
	"go/ast"
	"regexp"
	"strings"
	"testing"
)

// repositoryMethodRE is the closed grammar: Add / AddMany for new aggregates, Get / List /
// Count / Exists for reads, UpdateByID (and its batch and period forms) for closure-based
// mutation.
var repositoryMethodRE = regexp.MustCompile(`^(Add|AddMany)$|^(Get|List|Count|Exists)[A-Z]\w*$|^Update(Open)?By(ID|IDs|Keys|Period)$`)

// repositoryForbiddenRE catches the shapes the grammar exists to keep out even when a prefix
// matches: an "Or" branch (GetOrCreate), Save, Upsert, Refresh.
var repositoryForbiddenRE = regexp.MustCompile(`Or([A-Z]|$)|Save|Upsert|Refresh`)

// repositoryGrammarAllowlist is closed; each entry names its reason and its canon. Nothing else.
// arch-relaxation: TestArch_TDL_RepositoryGrammar | Closed list, one reason each: login's atomic lockout statements (ADR 0068 D12 as amended, M1), impersonation Store.Remove (a time-boxed grant revoked at once, ADR 0045, RFC 7009) and notification UpdateAllUnreadForRecipient (one set-based statement, EF Core ExecuteUpdate canon) (ADR 0085).
var repositoryGrammarAllowlist = map[string]bool{
	// login's atomic lockout statements (ADR 0068 D12, amended for M1; owner IDa2 renames them
	// to these names).
	"internal/identity/domain/login.Repository.UpdateByIDsOnFailedLogins":     true,
	"internal/identity/domain/login.Repository.UpdateByIDOnSuccessfulLogin":   true,
	"internal/identity/domain/login.Repository.UpdateByIDOnAcceptedElsewhere": true,
	"internal/identity/domain/login.Repository.AddLockEvents":                 true,
	// An impersonation session is a time-boxed grant, not a business record: ending one must
	// revoke it at once rather than at its TTL (ADR 0045; RFC 7009 token revocation). The
	// never-delete rule covers business records; the audit trail keeps the session's history.
	"internal/identity/domain/impersonation.Store.Remove": true,
	// Read-all is one set-based statement, WHERE state = 'unread', which is exactly MarkRead's
	// rule; loading every unread notification to flip it adds a round trip per row and no
	// invariant, and UpdateByID discards MarkedReadEvent as well (EF Core ExecuteUpdate, "bulk
	// updates": set-based writes bypass the aggregate when no rule needs it).
	"internal/notifications/domain/notification.Repository.UpdateAllUnreadForRecipient": true,
}

// TestArch_TDL_RepositoryGrammar holds every domain interface named Repository, *Repository,
// *Ledger or *Store to the closed method grammar. It replaces the prefix-only
// RepositoryHasNoSaveOrUpsertMethod and RepositoryHasNoBusinessVerbMethods, which saw only
// files named repository.go and let GetOrCreate, AddOrRefreshTwins and UpdateMonth through.
func TestArch_TDL_RepositoryGrammar(t *testing.T) {
	t.Parallel()
	for k := range repositoryGrammarAllowlist {
		requirePathsExist(t, repoRoot(t), "TestArch_TDL_RepositoryGrammar", strings.SplitN(k, ".", 2)[0])
	}
	runGate(t, "TestArch_TDL_RepositoryGrammar", checkRepositoryGrammar)
}

func checkRepositoryGrammar(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if !strings.Contains(rel, "/domain/") {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		pkgDir := rel[:strings.LastIndex(rel, "/")]
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || !isRepositoryName(ts.Name.Name) {
					continue
				}
				it, ok := ts.Type.(*ast.InterfaceType)
				if !ok {
					continue
				}
				for _, m := range it.Methods.List {
					for _, n := range m.Names {
						if repositoryGrammarAllowlist[pkgDir+"."+ts.Name.Name+"."+n.Name] {
							continue
						}
						if repositoryMethodRE.MatchString(n.Name) && !repositoryForbiddenRE.MatchString(n.Name) {
							continue
						}
						out = append(out, finding{
							key: rel + ":" + ts.Name.Name + "." + n.Name,
							msg: "repository methods are Add|AddMany, Get*|List*|Count*|Exists*, Update[Open]By(ID|IDs|Keys|Period); no Or, Save, Upsert, Refresh",
						})
					}
				}
			}
		}
	})
	return out
}

// isRepositoryName reports whether an interface name puts it under the grammar.
func isRepositoryName(name string) bool {
	return name == "Repository" || strings.HasSuffix(name, "Repository") ||
		strings.HasSuffix(name, "Ledger") || strings.HasSuffix(name, "Store")
}
