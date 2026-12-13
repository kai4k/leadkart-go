// audit_arch_test.go — Principle N: Audit log discipline.
//
// ADR 0027: the outbox doubles as the audit log. GDPR Art. 5 §1(f) + SOC 2 CC7.2.
// Gates: audit table append-only; writes carry Actor+Action; no sensitive payload.

package architecture_test

import (
	"go/ast"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestArch_EveryAuthnEventAudited asserts auth-change handler files reference
// an integration event, outbox write, or state-mutation call.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_EveryAuthnEventAudited(t *testing.T) {
	t.Parallel()

	authChangeNames := []string{
		"change_password", "admin_password_reset", "email_change",
		"impersonation",
	}
	root := internalDir(t)
	var bad []string

	cmdDir := filepath.Join(root, "identity", "app", "command")
	walkGoFiles(t, cmdDir, false, func(path string, src []byte) {
		base := strings.ToLower(filepath.Base(path))
		match := false
		for _, n := range authChangeNames {
			if strings.Contains(base, n) {
				match = true
				break
			}
		}
		if !match {
			return
		}
		body := string(src)
		// Direct event/audit refs, OR aggregate-state-mutation calls
		// that produce events transitively (UpdateByID + aggregate
		// state mutation publish events into the outbox).
		if strings.Contains(body, "integrationevents.") ||
			strings.Contains(body, "outbox") ||
			strings.Contains(body, "Audit") ||
			strings.Contains(body, "RecordEvent") ||
			strings.Contains(body, "AppendEvent") ||
			strings.Contains(body, ".UpdateByID(") ||
			strings.Contains(body, ".Add(") ||
			strings.Contains(body, ".Save(") ||
			strings.Contains(body, ".Put(") ||
			strings.Contains(body, ".Delete(") {
			return
		}
		bad = append(bad, pathToSlash(path))
	})

	if len(bad) > 0 {
		t.Fatalf("auth-CHANGE handler lacks integration-event/Audit ref (state-change handlers need structured audit signal):\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// TestArch_AuditLogIsAppendOnly asserts audit_log_entry has no UPDATE or DELETE
// RLS policies. An UPDATE policy lets a compromised service role edit history.
func TestArch_AuditLogIsAppendOnly(t *testing.T) {
	t.Parallel()

	mutPolRE := regexp.MustCompile(`(?is)CREATE\s+POLICY\s+\w+\s+ON\s+\w+\.audit_log_entry\s+FOR\s+(UPDATE|DELETE)`)
	var bad []string

	for _, m := range loadMigrations(t) {
		stripped := stripSQLComments(m.text)
		if mm := mutPolRE.FindStringSubmatch(stripped); mm != nil {
			bad = append(bad, filepath.Base(m.path)+": "+mm[1]+" policy on audit_log_entry")
		}
	}

	if len(bad) > 0 {
		t.Fatalf("audit_log_entry has UPDATE/DELETE policy — must be append-only:\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// auditEntryRequiredKeys are the members every audit row names (ADR 0087): who acted (UserID; uuid.Nil
// for an anonymous write, but named), in which company (TenantID), what (Action) and how it ended
// (Succeeded).
var auditEntryRequiredKeys = []string{"Action", "UserID", "TenantID", "Succeeded"}

// auditEntryLiterals returns every non-empty audit.Entry composite literal in the production Go under
// the given roots (tests excluded), and as offences the required keys each leaves out and every empty
// row: an empty literal, a `var e audit.Entry` with no value, new(audit.Entry) (review AUD M-6). The one
// empty literal allowed is the zero value an error path returns beside its error
// (`return audit.Entry{}, err`), which is never written. An audit row
// is always built this way: the writer takes an [audit.Entry] by value ([audit.Writer.Write] and
// WriteStrict, called on the writer or on a consumer-side interface), so the literal is where the row's
// members are decided, whatever the call looks like.
func auditEntryLiterals(t *testing.T, roots ...string) (sites []string, offences []string) {
	t.Helper()
	for _, root := range roots {
		walkGoFiles(t, root, false, func(path string, src []byte) {
			fset, f := parseFile(t, path, src)
			if f == nil {
				return
			}
			errorPathZero := map[ast.Expr]bool{}
			ast.Inspect(f, func(n ast.Node) bool {
				if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) >= 2 && !isNilIdent(ret.Results[len(ret.Results)-1]) {
					for _, r := range ret.Results[:len(ret.Results)-1] {
						errorPathZero[r] = true
					}
				}
				return true
			})
			ast.Inspect(f, func(n ast.Node) bool {
				if empty := emptyAuditEntry(n, errorPathZero); empty != nil {
					offences = append(offences, pathToSlash(path)+":"+itoa(fset.Position(empty.Pos()).Line)+" is an empty audit row (no actor, target, action or result)")
					return true
				}
				lit, ok := n.(*ast.CompositeLit)
				if !ok || len(lit.Elts) == 0 {
					return true
				}
				if pkg, name := callPkgAndName(lit.Type); pkg != "audit" || name != "Entry" {
					return true
				}
				site := pathToSlash(path) + ":" + itoa(fset.Position(lit.Pos()).Line)
				sites = append(sites, site)
				keys := map[string]bool{}
				for _, el := range lit.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if id, ok := kv.Key.(*ast.Ident); ok {
							keys[id.Name] = true
						}
					}
				}
				var missing []string
				for _, k := range auditEntryRequiredKeys {
					if !keys[k] {
						missing = append(missing, k)
					}
				}
				if len(missing) > 0 {
					offences = append(offences, site+" leaves out "+strings.Join(missing, ", "))
				}
				return true
			})
		})
	}
	return sites, offences
}

// isAuditEntryType reports whether e names audit.Entry.
func isAuditEntryType(e ast.Expr) bool {
	pkg, name := callPkgAndName(e)
	return pkg == "audit" && name == "Entry"
}

// emptyAuditEntry returns n when it builds an empty audit row: an audit.Entry{} literal that is not an
// error path's zero value (allowed), a `var e audit.Entry` with no value, or new(audit.Entry).
func emptyAuditEntry(n ast.Node, allowed map[ast.Expr]bool) ast.Node {
	switch x := n.(type) {
	case *ast.CompositeLit:
		if len(x.Elts) == 0 && isAuditEntryType(x.Type) && !allowed[x] {
			return x
		}
	case *ast.ValueSpec:
		if x.Type != nil && isAuditEntryType(x.Type) && len(x.Values) == 0 {
			return x
		}
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "new" && len(x.Args) == 1 && isAuditEntryType(x.Args[0]) {
			return x
		}
	}
	return nil
}

// TestArch_AuditEntryHasActorTargetActionResult asserts every audit row the code builds names its
// actor, target, action and result: each non-empty audit.Entry literal in production Go under
// internal/ and cmd/ keys Action, UserID, TenantID and Succeeded (ADR 0087). It replaces a text scan
// for `audit.Write*(` calls, a shape no call site has (rows are written by a writer method), which
// matched nothing; it also fails when it finds fewer literals than the known writers (the Watermill
// audit middleware, the platform-access trail and the edge write audit), so it cannot go quiet again.
// Scope: production — applies to non-test files.
//
// arch-test:no-negative-fixture (the plants are in TestAuditEntryGate_NamesItsPlants, which runs this same scan over a scratch tree)
func TestArch_AuditEntryHasActorTargetActionResult(t *testing.T) {
	t.Parallel()

	root := repoRoot(t)
	sites, offences := auditEntryLiterals(t, filepath.Join(root, "internal"), filepath.Join(root, "cmd"))
	if len(offences) > 0 {
		t.Fatalf("an audit row leaves out its actor, target, action or result:\n  %s", strings.Join(offences, "\n  "))
	}
	for _, writer := range []string{"internal/common/messaging/middleware.go", "cmd/api/platform_access_audit.go", "cmd/api/write_audit.go"} {
		if !slices.ContainsFunc(sites, func(s string) bool { return strings.Contains(s, writer+":") }) {
			t.Errorf("the scan found no audit.Entry literal in %s: the gate no longer sees the rows it guards (found %v)", writer, sites)
		}
	}
}

// TestAuditEntryGate_NamesItsPlants runs the gate's scan over a scratch tree: a row that leaves out
// its actor and result is named, and so is an empty row (an empty literal, a bare `var e audit.Entry`,
// new(audit.Entry); review AUD M-6); a complete row and the zero value an error path returns with its
// error are not.
func TestAuditEntryGate_NamesItsPlants(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	const head = "package fixture\n\nimport \"github.com/leadkart/leadkart-go/internal/common/audit\"\n\n"
	for name, body := range map[string]string{
		"bad.go": head + "func incomplete() audit.Entry { return audit.Entry{Action: \"api.write\", TenantID: tn} }\n\n" +
			"func none() audit.Entry { return audit.Entry{} }\n\n" +
			"func declared() { var e audit.Entry; e.Action = \"api.write\"; write(e) }\n\n" +
			"func allocated() { write(*new(audit.Entry)) }\n\n" +
			"func nilError() (audit.Entry, error) { return audit.Entry{}, nil }\n",
		"good.go": head + "func complete() audit.Entry {\n\treturn audit.Entry{Action: \"api.write\", UserID: p, TenantID: tn, Succeeded: true}\n}\n\n" +
			"func failed() (audit.Entry, error) { return audit.Entry{}, err }\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sites, offences := auditEntryLiterals(t, dir)
	if len(sites) != 2 {
		t.Fatalf("the scan found %d literals in the fixture, want 2: %v", len(sites), sites)
	}
	if len(offences) != 5 || !slices.ContainsFunc(offences, func(o string) bool { return strings.Contains(o, "UserID, Succeeded") }) {
		t.Fatalf("offences = %v, want the incomplete row and the four empty rows of bad.go", offences)
	}
	for _, o := range offences {
		if !strings.Contains(o, "bad.go") {
			t.Errorf("offence %q is not in bad.go", o)
		}
	}
}

// TestArch_NoSensitivePayloadInAudit asserts audit call sites don't include
// password/secret/token literal keys in a 400-char window.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoSensitivePayloadInAudit(t *testing.T) {
	t.Parallel()

	root := internalDir(t)
	auditExprRE := regexp.MustCompile(`(?:audit\.\w+\(|Audit\s*\{|AuditPayload\s*\{)`)
	sensitiveRE := regexp.MustCompile(`(?i)"(password|secret|api_key|access_token|refresh_token|otp|plaintext_password)"`)
	var bad []string

	walkGoFiles(t, root, false, func(path string, src []byte) {
		body := string(src)
		idx := auditExprRE.FindAllStringIndex(body, -1)
		for _, loc := range idx {
			end := loc[1] + 400
			if end > len(body) {
				end = len(body)
			}
			window := body[loc[1]:end]
			if sensitiveRE.MatchString(window) {
				bad = append(bad, pathToSlash(path)+":"+itoa(lineNumberAt(body, loc[0])))
			}
		}
	})

	if len(bad) > 0 {
		t.Fatalf("audit call site references password/secret/token field — sensitive payload leak:\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// auditDeleteRE finds a statement that removes the audit trail: DELETE FROM,
// TRUNCATE or DROP TABLE naming common.audit_log_entry (alone or in a list of tables), or
// DROP SCHEMA common, which takes it with it. It runs over [normaliseSQLSource] text,
// where quotes, string concatenation and SQL comments are gone.
//
// What a text gate cannot see, by design: a statement built with fmt.Sprintf or from a
// named constant, a table renamed before it is dropped, and dynamic SQL inside a function.
// Those are held back by the database, not by this scan: the application role has no
// DELETE, TRUNCATE or DROP on the table (pg.TablePrivilegeExceptions, the boot check).
var auditDeleteRE = regexp.MustCompile(`(?is)(` +
	`(DELETE\s+FROM|TRUNCATE(\s+TABLE)?|DROP\s+TABLE(\s+IF\s+EXISTS)?)\s+(ONLY\s+)?([\w.]+\s*,\s*)*(common\s*\.\s*)?audit_log_entry\b` +
	`|DROP\s+SCHEMA(\s+IF\s+EXISTS)?\s+([\w.]+\s*,\s*)*common\b)`)

// sqlCommentRE matches an SQL comment: a block comment, or a line comment that starts a
// line or follows whitespace (so a Go "n--" is left alone).
var sqlCommentRE = regexp.MustCompile(`(?s)/\*.*?\*/|(?m)(^|\s)--[^\n]*`)

// concatRE matches the join of two adjacent string literals in Go
// ("DELETE FROM " + "common.audit_log_entry", either quote kind, across lines).
var concatRE = regexp.MustCompile(`[\x22\x60]\s*\+\s*[\x22\x60]`)

// normaliseSQLSource undoes what hides a statement from a text scan: string
// concatenation and the quotes around identifiers ("common"."audit_log_entry",
// \"audit_log_entry\" inside a Go string).
func normaliseSQLSource(src string) string {
	src = concatRE.ReplaceAllString(src, "")
	src = strings.NewReplacer(`\"`, "", `"`, "", "`", "").Replace(src)
	return sqlCommentRE.ReplaceAllString(src, " ")
}

// upBlock is the part of a goose migration that runs on the way up. The Down block
// of an earlier migration may legitimately name a statement the Up block removed.
func upBlock(src string) string {
	up, _, _ := strings.Cut(src, "-- +goose Down")
	return up
}

// auditTrailDeleters returns the files under root (the repository root) that
// remove the audit trail: production Go under internal/ and cmd/, every .sql file
// there, and the Up block of every migration, which is the owner role's way in (the
// application role holds no DELETE on it, the owner role can).
func auditTrailDeleters(t *testing.T, root string) []string {
	t.Helper()
	var bad []string
	check := func(path string, src []byte) {
		if auditDeleteRE.MatchString(normaliseSQLSource(string(src))) {
			bad = append(bad, pathToSlash(path))
		}
	}
	for _, dir := range []string{filepath.Join(root, "internal"), filepath.Join(root, "cmd")} {
		walkGoFiles(t, dir, false, check)
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".sql" {
				return nil
			}
			if src, rerr := os.ReadFile(path); rerr == nil {
				check(path, src)
			}
			return nil
		})
	}
	_ = filepath.WalkDir(filepath.Join(root, "migrations"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".sql" {
			return nil
		}
		if src, rerr := os.ReadFile(path); rerr == nil {
			check(path, []byte(upBlock(string(src))))
		}
		return nil
	})
	return bad
}

// TestArch_NothingDeletesTheAuditTrail pins the owner rule "we never delete any data"
// (ADR 0071) for the audit trail: no production Go or SQL source, and no migration's
// Up block, deletes from, truncates or drops common.audit_log_entry, quoted or
// built by concatenation or not, so no scheduled job can either. The database side
// is the revoked DELETE grant (pg.TablePrivilegeExceptions) and the boot check.
// Scope: production, plus the Up block of migrations.
//
// arch-test:no-negative-fixture (the ten plants are in TestAuditDeleteGate_CatchesItsPlants, which runs this same scan over a scratch tree)
func TestArch_NothingDeletesTheAuditTrail(t *testing.T) {
	t.Parallel()

	if bad := auditTrailDeleters(t, repoRoot(t)); len(bad) > 0 {
		t.Fatalf("source deletes from the audit trail (it is kept forever, ADR 0071):\n  %s", strings.Join(bad, "\n  "))
	}
}

// TestAuditDeleteGate_CatchesItsPlants plants ten ways of deleting the audit
// trail in a scratch tree and requires the gate to name each; a REVOKE (what the
// migration that removed the grant says) and a Down block must stay quiet.
func TestAuditDeleteGate_CatchesItsPlants(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const pkg = "package x\n\nvar q = "
	plants := map[string]string{
		"internal/m/plain.go":                 pkg + "`DELETE FROM common.audit_log_entry WHERE true`\n",
		"internal/m/purge.sql":                "DELETE FROM common.audit_log_entry;\n",
		"migrations/20990101000001_purge.sql": "-- +goose Up\nDELETE FROM common.audit_log_entry WHERE created_at < now();\n-- +goose Down\nSELECT 1;\n",
		"cmd/x/quoted.go":                     pkg + "`DELETE FROM \"common\".\"audit_log_entry\"`\n",
		"internal/m/concat.go":                pkg + "\"DELETE FROM \" +\n\t\"common.\" + \"audit_log_entry\"\n",
		// Review G2c N6: the forms the first five missed.
		"internal/m/multitruncate.go":               pkg + "`TRUNCATE common.dead_letter_replay, common.audit_log_entry`\n",
		"internal/m/multidrop.go":                   pkg + "`DROP TABLE IF EXISTS common.outbox, common.audit_log_entry CASCADE`\n",
		"internal/m/dropschema.go":                  pkg + "`DROP SCHEMA common CASCADE`\n",
		"internal/m/blockcomment.go":                pkg + "`DELETE /* tidy up */ FROM common.audit_log_entry`\n",
		"migrations/20990101000004_linecomment.sql": "-- +goose Up\nDELETE -- old rows\n  FROM common.audit_log_entry;\n-- +goose Down\nSELECT 1;\n",
	}
	for rel, body := range plants {
		write(rel, body)
	}
	write("migrations/20990101000002_revoke.sql", "-- +goose Up\nREVOKE DELETE ON common.audit_log_entry FROM leadkart_app;\n-- +goose Down\nGRANT DELETE ON common.audit_log_entry TO leadkart_app;\n")
	write("migrations/20990101000003_old.sql", "-- +goose Up\nSELECT 1;\n-- +goose Down\nDELETE FROM common.audit_log_entry;\n")
	write("internal/m/ok.go", pkg+"`SELECT * FROM common.audit_log_entry`\n")
	write("internal/m/ok_comment.go", pkg+"`SELECT 1 -- DELETE FROM common.audit_log_entry`\n")
	write("internal/m/ok_schema.go", pkg+"`DROP SCHEMA tmp_common`\n")

	got := auditTrailDeleters(t, root)
	for rel := range plants {
		if !slices.ContainsFunc(got, func(g string) bool { return strings.HasSuffix(g, rel) }) {
			t.Errorf("the gate missed the plant %s", rel)
		}
	}
	if len(got) != len(plants) {
		t.Errorf("the gate named %d files, want exactly the %d plants: %v", len(got), len(plants), got)
	}
}

// actorBindingCalls are the calls that bind a request's actor on its context: the verified claims, the
// company and the act chain (pkg "" is a call from inside authn).
var actorBindingCalls = map[[2]string]bool{
	{"", "WithClaims"}: true, {"authn", "WithClaims"}: true, {"tenancy", "WithID"}: true, {"actclaim", "WithContext"}: true,
}

// actorBinders returns every function (a declaration or a function literal, each judged on its own
// body) in the production Go under root that binds an actor, named file:line, and as offences those that
// do not also call noteActor, which tells the edge write audit who acts (ADR 0087).
func actorBinders(t *testing.T, root string) (binders []string, offences []string) {
	t.Helper()
	walkGoFiles(t, root, false, func(path string, src []byte) {
		fset, f := parseFile(t, path, src)
		if f == nil {
			return
		}
		var judge func(fn ast.Node, body *ast.BlockStmt)
		judge = func(fn ast.Node, body *ast.BlockStmt) {
			binds, notes := false, false
			ast.Inspect(body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.FuncLit:
					judge(x, x.Body)
					return false
				case *ast.CallExpr:
					pkg, name := callPkgAndName(x.Fun)
					binds = binds || actorBindingCalls[[2]string{pkg, name}]
					notes = notes || (pkg == "" && name == "noteActor")
				}
				return true
			})
			if !binds {
				return
			}
			site := pathToSlash(path) + ":" + itoa(fset.Position(fn.Pos()).Line)
			binders = append(binders, site)
			if !notes {
				offences = append(offences, site+" binds an actor without noteActor")
			}
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				judge(fd, fd.Body)
			}
		}
	})
	return binders, offences
}

// TestArch_EveryActorBindingNotesTheActor asserts every place the request path binds an actor (the
// verified claims, the company, the act chain) also calls noteActor, so the edge write audit names who
// acted whichever door bound them (review AUD M-2): the bearer door, the platform operator, the path
// door and the header door. It fails when it finds fewer binders than those four, so it cannot go quiet.
// Scope: production — internal/identity/ports/authn, the one package that binds a request's actor.
//
// arch-test:no-negative-fixture (the plants are in TestActorBindingGate_NamesItsPlants, which runs this same scan over a scratch tree)
func TestArch_EveryActorBindingNotesTheActor(t *testing.T) {
	t.Parallel()

	binders, offences := actorBinders(t, filepath.Join(repoRoot(t), "internal", "identity", "ports", "authn"))
	if len(offences) > 0 {
		t.Fatalf("an actor is bound without noteActor (the write audit would not know who acted):\n  %s", strings.Join(offences, "\n  "))
	}
	for _, file := range []string{"authn.go", "authorize.go", "tenant_scope.go"} {
		if !slices.ContainsFunc(binders, func(s string) bool { return strings.Contains(s, "/authn/"+file+":") }) {
			t.Errorf("the scan found no actor binding in %s: the gate no longer sees the doors it guards (found %v)", file, binders)
		}
	}
	if len(binders) < 4 {
		t.Errorf("the scan found %d actor bindings, want at least the four doors: %v", len(binders), binders)
	}
}

// TestActorBindingGate_NamesItsPlants runs the gate's scan over a scratch tree: a function that binds
// the company without noteActor is named, and so is a closure that binds the act chain inside a function
// that notes elsewhere; a binding that notes is not.
func TestActorBindingGate_NamesItsPlants(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for name, body := range map[string]string{
		"bad.go": "package fixture\n\nfunc silent(ctx C) C { return tenancy.WithID(ctx, id) }\n\n" +
			"func outer(ctx C) { noteActor(ctx); go func() { _ = actclaim.WithContext(ctx, c) }() }\n",
		"good.go": "package fixture\n\nfunc bind(ctx C) C { ctx = WithClaims(ctx, c); noteActor(ctx); return ctx }\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	binders, offences := actorBinders(t, dir)
	if len(binders) != 3 {
		t.Fatalf("the scan found %d binders in the fixture, want 3: %v", len(binders), binders)
	}
	if len(offences) != 2 {
		t.Fatalf("offences = %v, want the two silent bindings of bad.go", offences)
	}
	for _, o := range offences {
		if !strings.Contains(o, "bad.go") {
			t.Errorf("offence %q is not in bad.go", o)
		}
	}
}
