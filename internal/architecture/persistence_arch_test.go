// persistence_arch_test.go — Principle 5: Persistence as Adapter.
//
// Per ADR 0004 (TDL repository canon) + ADR 0047 (boundary discipline)
// + Brandur "Postgres for everything" (ctx-tx pattern): persistence is
// an adapter — the domain owns the Repository interface, the
// adapters/ package supplies a concrete pgx-backed impl. App layer
// depends ONLY on the interface; the active pgx.Tx flows through ctx
// via pg.UnitOfWork.
//
// Tests in this file:
//   30. TestArch_RepositoriesHaveUpdateByIDFn
//   32. TestArch_NoDBTypesInDomainSignatures
//   33. TestArch_CtxFirstArgInRepoMethods
//   34. TestArch_AdaptersJoinParentUoW
//   35. TestArch_RepoErrorsAreTypedSentinels
//   36. TestArch_DomainAndAppDontImportPgxDriver
//
// (#31 NoCrossSchemaJoins relocated to db_schema_arch_test.go per the
//  14-principle taxonomy.)

package architecture_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// ----------------------------------------------------------------------------
// Test 30: TestArch_RepositoriesHaveUpdateByIDFn
// ----------------------------------------------------------------------------
//
// Every aggregate's Repository interface MUST expose `UpdateByID(ctx,
// id, fn)` so command handlers mutate state inside a transaction
// scope without leaking the active tx into the application layer.
//
// An APPEND-ONLY aggregate has no UpdateByID. Its Repository interface says so with
//
//	// arch-test:append-only table=<schema.table> — <reason>
//
// and the gate PROVES the claim instead of trusting it: (a) every method of the interface is an
// Add*, Get*, List*, Find*, Count* or Exists* (no Update*, Delete*, Remove*, Save*); (b) nothing under
// the module's adapters/ (a .sql file or a Go file) holds an UPDATE of, or a DELETE FROM, the table;
// (c) the table is created by a migration (a typo in the marker cannot hide a table). A Repository with
// neither UpdateByID nor the marker fails. There is no list of exceptions.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_RepositoriesHaveUpdateByIDFn(t *testing.T) {
	t.Parallel()

	migrations := readAllMigrations(t)
	var violations []string
	marked := 0

	for _, mod := range modulesUnderInternal(t) {
		domainDir := filepath.Join(internalDir(t), mod, "domain")
		entries, err := readDirSafe(domainDir)
		if err != nil {
			continue
		}
		adapters := readAdapterSources(t, filepath.Join(internalDir(t), mod, "adapters"))
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			pkgDir := filepath.Join(domainDir, e.Name())
			walkGoFiles(t, pkgDir, false, func(path string, src []byte) {
				_, f := parseFile(t, path, src)
				for _, repo := range repositoryInterfaces(f) {
					if appendOnlyMarker.MatchString(repo.doc) {
						marked++
					}
					for _, finding := range appendOnlyFindings(repo, adapters, migrations) {
						violations = append(violations, path+" — "+finding)
					}
				}
			})
		}
	}

	// A floor: a walk that finds nothing must not pass. Nine repositories carry the marker today; the floor
	// only rises when more do, and falls only when a marked repository stops being append-only (lane OA:
	// the opening receivables gained UpdateByID, a bill's missing number is filled once).
	const markedFloor = 9
	if marked < markedFloor {
		t.Errorf("the append-only walk found %d marked repositories, want at least %d: the gate is not reading them", marked, markedFloor)
	}

	if len(violations) > 0 {
		t.Logf("REPOSITORY UpdateByID VIOLATIONS — %d", len(violations))
		t.Logf("Per ADR 0004 (TDL Sep 2024 canon): command handlers MUST mutate")
		t.Logf("state via Repository.UpdateByID(ctx, id, func(*Agg) (bool, error)),")
		t.Logf("or the Repository is marked `// arch-test:append-only table=<schema.table> — <reason>` and proven so.")
		for _, v := range violations {
			t.Error(v)
		}
	}
}

// repoInterface is a Repository interface as the gate reads it.
type repoInterface struct {
	methods []string
	// embedded names the interfaces the Repository embeds: their methods are not read here, so an
	// append-only Repository may embed none.
	embedded []string
	doc      string
}

// repositoryInterfaces lists the `Repository` interfaces of a file with their method names and doc.
func repositoryInterfaces(f *ast.File) []repoInterface {
	var out []repoInterface
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, sp := range gd.Specs {
			ts, ok := sp.(*ast.TypeSpec)
			if !ok || ts.Name.Name != "Repository" {
				continue
			}
			iface, ok := ts.Type.(*ast.InterfaceType)
			if !ok {
				continue
			}
			r := repoInterface{}
			if gd.Doc != nil {
				r.doc = gd.Doc.Text()
			}
			if ts.Doc != nil {
				r.doc += ts.Doc.Text()
			}
			for _, m := range iface.Methods.List {
				if len(m.Names) == 0 {
					r.embedded = append(r.embedded, types.ExprString(m.Type))
				}
				for _, name := range m.Names {
					r.methods = append(r.methods, name.Name)
				}
			}
			out = append(out, r)
		}
	}
	return out
}

var (
	appendOnlyMarker = regexp.MustCompile(`arch-test:append-only\s+table=([a-z_]+\.[a-z_]+)\s+—\s+\S`)
	// appendOnlyMethods is an exact verb: Add, Get, List, Find, Count or Exists, then an uppercase letter,
	// a digit, an underscore or the end (so Getter and Addendum are not reads).
	appendOnlyMethods = regexp.MustCompile(`^(Add|Get|List|Find|Count|Exists)([A-Z0-9_]|$)`)
	// appendOnlyForbidden is a mutating word anywhere in a method name (AddOrUpdate, ListAndDelete).
	appendOnlyForbidden = regexp.MustCompile(`(Update|Upsert|Set|Delete|Remove|Save|Put|Patch|Mark)([A-Z0-9_]|$)`)
)

// appendOnlyFindings judges one Repository. adapters is the module's adapters sources, migrations the
// text of every migration.
func appendOnlyFindings(r repoInterface, adapters []string, migrations string) []string {
	for _, m := range r.methods {
		if m == "UpdateByID" {
			return nil
		}
	}
	marker := appendOnlyMarker.FindStringSubmatch(r.doc)
	if marker == nil {
		return []string{"Repository missing UpdateByID(ctx, id, fn) per TDL canon (or `// arch-test:append-only table=<schema.table> — <reason>`)"}
	}
	table := marker[1]
	var out []string
	for _, m := range r.methods {
		if !appendOnlyMethods.MatchString(m) || appendOnlyForbidden.MatchString(m) {
			out = append(out, "append-only Repository has the mutating method "+m)
		}
	}
	for _, e := range r.embedded {
		out = append(out, "append-only Repository embeds "+e+" whose methods the gate does not read; list them in the interface")
	}
	// Case-insensitive, any whitespace: UPDATE [ONLY], DELETE FROM [ONLY], TRUNCATE [TABLE] [ONLY], and an
	// INSERT of the table that ends in ON CONFLICT ... DO UPDATE (an upsert is an update).
	tbl := regexp.QuoteMeta(table)
	mutates := regexp.MustCompile(`(?is)\bupdate\s+(only\s+)?` + tbl + `\b|\bdelete\s+from\s+(only\s+)?` + tbl + `\b|\btruncate\s+(table\s+)?(only\s+)?` + tbl + `\b|\binsert\s+into\s+` + tbl + `\b[^;]*?\bon\s+conflict\b[^;]*?\bdo\s+update\b`)
	for _, src := range adapters {
		if loc := mutates.FindString(src); loc != "" {
			out = append(out, "append-only table "+table+" is changed by the adapters: `"+strings.Join(strings.Fields(loc), " ")+"`")
		}
	}
	if !regexp.MustCompile(`(?i)CREATE\s+TABLE\s+(IF NOT EXISTS\s+)?` + regexp.QuoteMeta(table) + `\b`).MatchString(migrations) {
		out = append(out, "append-only table "+table+" is created by no migration")
	}
	return out
}

// readAdapterSources is the text of every .sql and non-test .go file under an adapters dir.
func readAdapterSources(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if strings.HasSuffix(path, ".sql") || strings.HasSuffix(path, ".go") {
			b, rerr := os.ReadFile(path)
			if rerr != nil {
				t.Fatalf("read %s: %v", path, rerr)
			}
			out = append(out, string(b))
		}
		return nil
	})
	return out
}

// readAllMigrations is the text of every migration, joined.
func readAllMigrations(t *testing.T) string {
	t.Helper()
	entries, err := os.ReadDir(migrationsDir(t))
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	var sb strings.Builder
	for _, e := range entries {
		b, rerr := os.ReadFile(filepath.Join(migrationsDir(t), e.Name()))
		if rerr != nil {
			t.Fatalf("read %s: %v", e.Name(), rerr)
		}
		sb.Write(b)
	}
	return sb.String()
}

// TestAppendOnlyGate_CatchesItsPlants is the negative fixture of TestArch_RepositoriesHaveUpdateByIDFn: a
// marked repository that mutates fails, in each of the ways the gate proves.
func TestAppendOnlyGate_CatchesItsPlants(t *testing.T) {
	t.Parallel()
	const marker = "arch-test:append-only table=orders.payments — settled once\n"
	migrations := "CREATE TABLE orders.payments (id uuid);"
	clean := repoInterface{doc: marker, methods: []string{"Add", "GetByID", "ListByOrder", "CountByOrder"}}
	for name, c := range map[string]struct {
		repo     repoInterface
		adapters []string
		mig      string
		want     string // a substring of the finding; empty: none
	}{
		"a proven append-only repository":    {repo: clean, adapters: []string{"INSERT INTO orders.payments VALUES (1)"}, mig: migrations},
		"with UpdateByID it needs no marker": {repo: repoInterface{methods: []string{"Add", "UpdateByID"}}, mig: migrations},
		"no UpdateByID and no marker":        {repo: repoInterface{methods: []string{"Add"}}, mig: migrations, want: "missing UpdateByID"},
		"a marked repository with an Update method": {mig: migrations, want: "mutating method UpdateStatus",
			repo: repoInterface{doc: marker, methods: []string{"Add", "UpdateStatus"}}},
		"a marked repository with a Delete method": {mig: migrations, want: "mutating method DeleteByID",
			repo: repoInterface{doc: marker, methods: []string{"Add", "DeleteByID"}}},
		"a marked repository whose SQL has an UPDATE": {repo: clean, mig: migrations, want: "is changed by the adapters",
			adapters: []string{"-- name: Touch :exec\nUPDATE orders.payments SET amount = 1"}},
		"a marked repository whose SQL has a DELETE": {repo: clean, mig: migrations, want: "is changed by the adapters",
			adapters: []string{"delete from orders.payments where id = $1"}},
		"a marked repository whose SQL upserts": {repo: clean, mig: migrations, want: "is changed by the adapters",
			adapters: []string{"INSERT INTO orders.payments (id, amount)\nVALUES ($1, $2)\nON CONFLICT (id) DO UPDATE SET amount = EXCLUDED.amount"}},
		"a marked repository whose SQL has UPDATE ONLY": {repo: clean, mig: migrations, want: "is changed by the adapters",
			adapters: []string{"Update  ONLY orders.payments SET amount = 1"}},
		"a marked repository whose SQL truncates": {repo: clean, mig: migrations, want: "is changed by the adapters",
			adapters: []string{"TRUNCATE TABLE orders.payments"}},
		"a marked repository whose SQL truncates without TABLE": {repo: clean, mig: migrations, want: "is changed by the adapters",
			adapters: []string{"truncate orders.payments"}},
		"a marked repository with AddOrUpdate": {mig: migrations, want: "mutating method AddOrUpdate",
			repo: repoInterface{doc: marker, methods: []string{"Add", "AddOrUpdate"}}},
		"a marked repository with a verb prefix only": {mig: migrations, want: "mutating method Getter",
			repo: repoInterface{doc: marker, methods: []string{"Add", "Getter"}}},
		"a marked repository with ListAndDelete": {mig: migrations, want: "mutating method ListAndDelete",
			repo: repoInterface{doc: marker, methods: []string{"Add", "ListAndDelete"}}},
		"a marked repository embedding an interface": {mig: migrations, want: "embeds Mutator",
			repo: repoInterface{doc: marker, methods: []string{"Add"}, embedded: []string{"Mutator"}}},
		"a read named like a settled thing is fine": {mig: migrations,
			repo: repoInterface{doc: marker, methods: []string{"Add", "ListSettled", "GetByID", "ExistsOffset"}}},
		"a marker naming a table no migration creates": {repo: clean, mig: "CREATE TABLE orders.other (id uuid);", want: "created by no migration"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := appendOnlyFindings(c.repo, c.adapters, c.mig)
			if c.want == "" {
				if len(got) != 0 {
					t.Fatalf("want no finding, got %v", got)
				}
				return
			}
			if len(got) == 0 || !strings.Contains(strings.Join(got, "|"), c.want) {
				t.Fatalf("want a finding with %q, got %v", c.want, got)
			}
		})
	}
}

// ----------------------------------------------------------------------------
// Test 32: TestArch_NoDBTypesInDomainSignatures
// ----------------------------------------------------------------------------
//
// Domain methods + Repository interfaces never use `pgtype.*`, `pgx.*`,
// or `pgxpool.*` types in signatures. The DB driver's vocabulary is a
// substrate concern — let the adapter convert. A pgtype in a domain
// signature drags the entire driver into the dependency graph + ties
// the domain to one specific Postgres client.
//
// Detection: parse every non-test file under internal/<mod>/domain/;
// flag any SelectorExpr with X named pgtype/pgx/pgxpool inside a
// FieldList of any FuncDecl / InterfaceType / StructType.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoDBTypesInDomainSignatures(t *testing.T) {
	t.Parallel()

	bannedPkgs := map[string]bool{
		"pgtype":  true,
		"pgx":     true,
		"pgxpool": true,
	}

	type violation struct {
		file string
		line int
		why  string
	}
	var violations []violation

	for _, mod := range modulesUnderInternal(t) {
		domainDir := filepath.Join(internalDir(t), mod, "domain")
		walkGoFiles(t, domainDir, false, func(path string, src []byte) {
			// Also catch the import directly.
			for _, imp := range parseImports(t, path, src) {
				for banned := range bannedPkgs {
					if strings.Contains(imp, "/"+banned+"/") || strings.HasSuffix(imp, "/"+banned) {
						violations = append(violations, violation{
							file: path,
							line: 0,
							why:  "imports " + imp,
						})
					}
				}
			}
			fset, f := parseFile(t, path, src)
			ast.Inspect(f, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				id, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				if bannedPkgs[id.Name] {
					violations = append(violations, violation{
						file: path,
						line: fset.Position(sel.Pos()).Line,
						why:  "uses " + id.Name + "." + sel.Sel.Name,
					})
				}
				return true
			})
		})
	}

	if len(violations) > 0 {
		t.Logf("DB-TYPES-IN-DOMAIN VIOLATIONS — %d", len(violations))
		t.Logf("pgtype / pgx / pgxpool types in a domain signature drag the")
		t.Logf("entire driver into the dependency graph. Convert in the adapter.")
		for _, v := range violations {
			t.Errorf("%s:%d — %s", v.file, v.line, v.why)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 33: TestArch_CtxFirstArgInRepoMethods
// ----------------------------------------------------------------------------
//
// Every method on a `Repository` interface (and any sub-interface
// declared in `internal/<mod>/domain/<agg>/repository.go`) takes
// `ctx context.Context` as the first parameter. Per Brandur ctx-tx
// pattern + Cheney "always carry ctx": cancellation, deadline, and
// tx propagation all flow through ctx.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_CtxFirstArgInRepoMethods(t *testing.T) {
	t.Parallel()

	type violation struct {
		file   string
		line   int
		method string
	}
	var violations []violation

	for _, mod := range modulesUnderInternal(t) {
		domainDir := filepath.Join(internalDir(t), mod, "domain")
		walkGoFiles(t, domainDir, false, func(path string, src []byte) {
			fset, f := parseFile(t, path, src)
			ast.Inspect(f, func(n ast.Node) bool {
				ts, ok := n.(*ast.TypeSpec)
				if !ok {
					return true
				}
				if !strings.HasSuffix(ts.Name.Name, "Repository") {
					return true
				}
				iface, ok := ts.Type.(*ast.InterfaceType)
				if !ok {
					return true
				}
				for _, m := range iface.Methods.List {
					ft, ok := m.Type.(*ast.FuncType)
					if !ok || ft.Params == nil || len(ft.Params.List) == 0 {
						continue
					}
					first := ft.Params.List[0].Type
					okCtx := false
					if sel, ok := first.(*ast.SelectorExpr); ok {
						if id, ok := sel.X.(*ast.Ident); ok && id.Name == "context" && sel.Sel.Name == "Context" {
							okCtx = true
						}
					}
					if !okCtx {
						for _, name := range m.Names {
							violations = append(violations, violation{
								file:   path,
								line:   fset.Position(name.Pos()).Line,
								method: name.Name,
							})
						}
					}
				}
				return true
			})
		})
	}

	if len(violations) > 0 {
		t.Logf("REPO METHOD ctx-FIRST VIOLATIONS — %d", len(violations))
		t.Logf("Per Cheney + Brandur: ctx is the FIRST parameter of every")
		t.Logf("repository method. Cancellation + deadline + tx-stashing all flow")
		t.Logf("through it.")
		for _, v := range violations {
			t.Errorf("%s:%d — %s does not take ctx as first arg", v.file, v.line, v.method)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 34: TestArch_AdaptersJoinParentUoW
// ----------------------------------------------------------------------------
//
// Every adapter `Add` / `Update*` / `Delete*` method calls
// `pg.TxFromContext(ctx)` to check for a parent UnitOfWork before
// opening its own tx. Per ADR 0047: app handlers compose multi-
// aggregate writes via UoW; adapters that ignore the parent tx
// silently split atomic operations into separate transactions.
//
// Detection: the function body's CODE (its syntax tree, never its comments)
// calls something named `TxFromContext`, `addOnTx` or `runInTx` (matches
// `pg.TxFromContext(ctx)` and any equivalent dot-import or rename). A body
// that makes no call at all (a no-op the interface asks for, such as a counter
// that keeps no event) runs no statement, so it has no transaction to join and
// is not a violation.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_AdaptersJoinParentUoW(t *testing.T) {
	t.Parallel()

	// Allow-list: adapters that never need to join a parent tx (read-
	// only adapters; outbox forwarder).
	// arch-relaxation: TestArch_AdaptersJoinParentUoW | Adapters that never join a parent transaction: read-only adapters, the outbox forwarder and writer.
	allowList := []string{
		"internal/identity/adapters/audit_reader_pg.go",
		"internal/identity/adapters/auth_router_pg.go",
		"internal/identity/adapters/keyset_explain_integration_test.go",
		"internal/identity/adapters/outbox_writer.go",
		"internal/identity/adapters/passwordpolicy_offline_list.go",
		"internal/identity/adapters/platform_stats_pg.go",
		"internal/identity/adapters/role_hierarchy_edges_pg.go",
		"internal/identity/adapters/search_index_pg.go",
		"internal/identity/adapters/security_stamp_cache.go",
	}
	requirePathsExist(t, repoRoot(t), "TestArch_AdaptersJoinParentUoW", allowList...)

	type violation struct {
		file string
		line int
		fn   string
	}
	var violations []violation

	for _, mod := range modulesUnderInternal(t) {
		adaptersDir := filepath.Join(internalDir(t), mod, "adapters")
		walkGoFiles(t, adaptersDir, false, func(path string, src []byte) {
			slashPath := pathToSlash(path)
			for _, allowed := range allowList {
				if strings.HasSuffix(slashPath, allowed) {
					return
				}
			}
			if !strings.HasSuffix(slashPath, "_pg.go") {
				return
			}
			fset, f := parseFile(t, path, src)
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Recv == nil || fd.Body == nil {
					continue
				}
				name := fd.Name.Name
				if !strings.HasPrefix(name, "Add") && !strings.HasPrefix(name, "Update") && !strings.HasPrefix(name, "Delete") {
					continue
				}
				calls := calledNames(fd.Body)
				if len(calls) == 0 {
					continue // runs no statement: nothing to join
				}
				if slices.ContainsFunc(calls, joinsParentTx) {
					continue
				}
				violations = append(violations, violation{
					file: path,
					line: fset.Position(fd.Pos()).Line,
					fn:   name,
				})
			}
		})
	}

	if len(violations) > 0 {
		t.Logf("ADAPTER UoW-JOIN VIOLATIONS — %d", len(violations))
		t.Logf("Per ADR 0047: every Add/Update/Delete in *_pg.go must check")
		t.Logf("pg.TxFromContext(ctx) (or call addOnTx) to join a parent UoW.")
		t.Logf("Without this, multi-aggregate writes silently split into")
		t.Logf("separate transactions.")
		for _, v := range violations {
			t.Errorf("%s:%d — %s lacks TxFromContext / addOnTx hook", v.file, v.line, v.fn)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 35: TestArch_RepoErrorsAreTypedSentinels
// ----------------------------------------------------------------------------
//
// Every repository method that can hit a missing row maps pgx.ErrNoRows
// to a package-level `Err<Agg>NotFound` sentinel, NOT bare wrap. Per
// Cheney error-handling canon + Go 1.13+ `errors.Is`: callers branch
// on `errors.Is(err, repo.ErrNotFound)` — a bare `%w` of pgx.ErrNoRows
// leaks the driver type to the app + breaks the sentinel contract.
//
// Detection: walk *_pg.go files; for any method body containing
// `pgx.ErrNoRows`, assert the same body also references a `ErrNotFound`
// (or `Err<Anything>NotFound`) sentinel — that's the canonical map.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_RepoErrorsAreTypedSentinels(t *testing.T) {
	t.Parallel()

	type violation struct {
		file string
		fn   string
	}
	var violations []violation

	for _, mod := range modulesUnderInternal(t) {
		adaptersDir := filepath.Join(internalDir(t), mod, "adapters")
		walkGoFiles(t, adaptersDir, false, func(path string, src []byte) {
			slashPath := pathToSlash(path)
			if !strings.HasSuffix(slashPath, "_pg.go") {
				return
			}
			fset, f := parseFile(t, path, src)
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				bodyStart := fset.Position(fd.Body.Lbrace).Offset
				bodyEnd := fset.Position(fd.Body.Rbrace).Offset
				if bodyStart < 0 || bodyEnd > len(src) {
					continue
				}
				fragment := string(src[bodyStart:bodyEnd])
				if !strings.Contains(fragment, "pgx.ErrNoRows") {
					continue
				}
				if strings.Contains(fragment, "NotFound") {
					continue
				}
				violations = append(violations, violation{
					file: path,
					fn:   fd.Name.Name,
				})
			}
		})
	}

	if len(violations) > 0 {
		t.Logf("REPO SENTINEL-MAPPING VIOLATIONS — %d", len(violations))
		t.Logf("Per Cheney: callers branch on errors.Is(err, repo.ErrNotFound).")
		t.Logf("A bare %%w wrap of pgx.ErrNoRows leaks the driver type to app/.")
		for _, v := range violations {
			t.Errorf("%s — %s references pgx.ErrNoRows but no NotFound sentinel", v.file, v.fn)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 36b: TestArch_PortsAdaptersDontDefineInterfaces (preserved from 19)
// ----------------------------------------------------------------------------
//
// Per Cheney "accept interfaces, return structs" + ADR 0047. Interfaces
// live with their CONSUMER (domain or app); ports/ and adapters/ ship
// concrete types. An interface declared in adapters/ almost always
// means "this concrete struct is forming its own substitution point"
// — usually a sign of inverted dependency.
//
// EXCEPTION list (consumer-side interfaces that legitimately live with
// their primary impl — typically because the consumer is a middleware
// in the same layer).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_PortsAdaptersDontDefineInterfaces(t *testing.T) {
	t.Parallel()

	type key struct{ fileSuffix, ifaceName string }
	// arch-relaxation: TestArch_PortsAdaptersDontDefineInterfaces | Consumer-side interfaces for middleware-local substitution points where the consumer and the implementation ship in one bundle (Go proverb: accept interfaces at the consumer).
	allowed := map[key]bool{
		{"internal/identity/adapters/security_stamp_cache.go", "PersonStampReader"}:             true,
		{"internal/identity/ports/subscribers/invalidate_cache.go", "SecurityStampInvalidator"}: true,
		{"internal/identity/ports/authn/authn.go", "Verifier"}:                                  true,
		{"internal/identity/ports/authn/security_stamp.go", "StampValidator"}:                   true,
		{"internal/identity/ports/authn/security_stamp.go", "SessionValidator"}:                 true, // same consumer (RequireFreshStamp), same validator value
	}

	type violation struct {
		file string
		typ  string
	}
	var violations []violation
	examined := map[string]bool{}

	for _, mod := range modulesUnderInternal(t) {
		for _, layer := range []string{"ports", "adapters"} {
			layerDir := filepath.Join(internalDir(t), mod, layer)
			walkGoFiles(t, layerDir, false, func(path string, src []byte) {
				_, f := parseFile(t, path, src)
				rel := repoRel(t, path)
				ast.Inspect(f, func(n ast.Node) bool {
					ts, ok := n.(*ast.TypeSpec)
					if !ok {
						return true
					}
					if !ast.IsExported(ts.Name.Name) {
						return true
					}
					if _, ok := ts.Type.(*ast.InterfaceType); !ok {
						return true
					}
					examined[rel+":"+ts.Name.Name] = true
					for k := range allowed {
						if strings.HasSuffix(rel, k.fileSuffix) && ts.Name.Name == k.ifaceName {
							return true
						}
					}
					violations = append(violations, violation{file: path, typ: ts.Name.Name})
					return true
				})
			})
		}
	}

	entries := make([]string, 0, len(allowed))
	for k := range allowed {
		entries = append(entries, k.fileSuffix+":"+k.ifaceName)
	}
	requireEntriesExamined(t, "TestArch_PortsAdaptersDontDefineInterfaces", entries, examined)

	if len(violations) > 0 {
		t.Logf("INTERFACE-IN-WRONG-LAYER VIOLATIONS — %d", len(violations))
		t.Logf("Per Cheney + ADR 0047: interfaces belong with their CONSUMER")
		t.Logf("(domain or app/), not with their implementation.")
		for _, v := range violations {
			t.Errorf("%s — type %s interface (should live with consumer)", v.file, v.typ)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 36c: TestArch_AppDoesntImportPorts (preserved from 19)
// ----------------------------------------------------------------------------
//
// Per ADR 0047: dependency flow is ports → app → domain. app/ may NOT
// import ports/ from any module.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_AppDoesntImportPorts(t *testing.T) {
	t.Parallel()

	type violation struct {
		file string
		imp  string
	}
	var violations []violation

	for _, mod := range modulesUnderInternal(t) {
		appDir := filepath.Join(internalDir(t), mod, "app")
		walkGoFiles(t, appDir, false, func(path string, src []byte) {
			for _, imp := range parseImports(t, path, src) {
				if strings.Contains(imp, "/internal/") && strings.Contains(imp, "/ports") {
					violations = append(violations, violation{file: path, imp: imp})
				}
			}
		})
	}

	if len(violations) > 0 {
		t.Logf("APP→PORTS DEPENDENCY-FLOW VIOLATIONS — %d", len(violations))
		t.Logf("Per ADR 0047: dependency flow is ports → app → domain.")
		for _, v := range violations {
			t.Errorf("%s\n  imports: %s", v.file, v.imp)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 36d: TestArch_DomainHasNoInfraImports (preserved from 19)
// ----------------------------------------------------------------------------
//
// Per ADR 0002 + ADR 0047 + Vernon IDDD ch. 4: domain is pure Go.
// Substrate concerns enter via domain-declared interfaces. Allowed
// common/* packages: the kernel leaves (kernel_arch_test.go, design §4.9).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_DomainHasNoInfraImports(t *testing.T) {
	t.Parallel()

	// A leaf with an import finding (I/O, a driver, a non-leaf) is no leaf for a domain
	// (TestArch_KernelLeavesArePure fails on it too): the gate stays as strict as its old closed list of pure packages.
	impure := impureKernelLeaves(t)

	forbiddenPrefixes := map[string]string{
		"github.com/jackc/pgx":               "DB driver — substrate concern",
		"github.com/ThreeDotsLabs/watermill": "message broker — substrate",
		"net/http":                           "HTTP — transport concern",
		"log/slog":                           "logger — substrate",
		"encoding/json":                      "serialisation — substrate",
		"github.com/redis":                   "cache substrate",
		"github.com/leadkart/leadkart-go/internal/common/pg":        "DB transactor — substrate",
		"github.com/leadkart/leadkart-go/internal/common/messaging": "broker wrapper — substrate",
		"github.com/leadkart/leadkart-go/internal/common/cache":     "cache wrapper — substrate",
	}

	type violation struct {
		file   string
		imp    string
		reason string
	}
	var violations []violation

	for _, mod := range modulesUnderInternal(t) {
		domainDir := filepath.Join(internalDir(t), mod, "domain")
		walkGoFiles(t, domainDir, false, func(path string, src []byte) {
			imports := parseImports(t, path, src)
			for _, imp := range imports {
				for pref, reason := range forbiddenPrefixes {
					if strings.HasPrefix(imp, pref) {
						violations = append(violations, violation{
							file:   path,
							imp:    imp,
							reason: reason,
						})
					}
				}
				const commonPrefix = "github.com/leadkart/leadkart-go/internal/common/"
				if strings.HasPrefix(imp, commonPrefix) {
					rest := strings.TrimPrefix(imp, commonPrefix)
					switch {
					case kernelLeaves[rest] == "":
						violations = append(violations, violation{
							file:   path,
							imp:    imp,
							reason: "common/" + rest + " is not a kernel leaf (kernel_arch_test.go)",
						})
					case impure[rest]:
						violations = append(violations, violation{
							file:   path,
							imp:    imp,
							reason: "common/" + rest + " is a kernel leaf with an import TestArch_KernelLeavesArePure refuses (I/O or a non-leaf); a domain reaches no infrastructure through a leaf",
						})
					}
				}
			}
		})
	}

	if len(violations) > 0 {
		t.Logf("DOMAIN-PURITY VIOLATIONS — %d", len(violations))
		t.Logf("Per ADR 0002 + 0047 + Vernon IDDD ch. 4: domain is pure Go.")
		t.Logf("Allowed common/* packages: the kernel leaves in kernel_arch_test.go: %s.", listKernel(kernelLeaves))
		for _, v := range violations {
			t.Errorf("%s\n  imports: %s\n  why: %s", v.file, v.imp, v.reason)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 36: TestArch_DomainAndAppDontImportPgxDriver
// ----------------------------------------------------------------------------
//
// Per ADR 0047: the pgx / pgxpool / pgtype driver lives ONLY in
// internal/<mod>/adapters/ + internal/common/pg/. Imports anywhere
// else mean a substrate concern leaked across the layer boundary.
//
// This is the positive-shaped complement of test 32 (which checks
// domain SIGNATURES); test 36 checks imports anywhere in domain + app.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_DomainAndAppDontImportPgxDriver(t *testing.T) {
	t.Parallel()

	forbiddenPrefixes := []string{
		"github.com/jackc/pgx",
	}

	type violation struct {
		file string
		imp  string
	}
	var violations []violation

	for _, mod := range modulesUnderInternal(t) {
		for _, layer := range []string{"domain", "app"} {
			layerDir := filepath.Join(internalDir(t), mod, layer)
			walkGoFiles(t, layerDir, false, func(path string, src []byte) {
				for _, imp := range parseImports(t, path, src) {
					for _, pref := range forbiddenPrefixes {
						if strings.HasPrefix(imp, pref) {
							violations = append(violations, violation{file: path, imp: imp})
						}
					}
				}
			})
		}
	}

	if len(violations) > 0 {
		t.Logf("PGX-IN-DOMAIN-OR-APP VIOLATIONS — %d", len(violations))
		t.Logf("Per ADR 0047: pgx + pgxpool + pgtype live ONLY in adapters/")
		t.Logf("+ internal/common/pg/. domain + app stay pgx-free.")
		for _, v := range violations {
			t.Errorf("%s — imports %s", v.file, v.imp)
		}
	}
}

// ============================================================================
// Principle S — CQRS discipline (3 tests added per the comprehensive catalog
// brief). ADR 0009 + Vernon IDDD ch. 4 (CQRS as a tactical separator).
// ============================================================================

// ----------------------------------------------------------------------------
// S1: TestArch_AppCommandDoesNotImportAppQuery
// ----------------------------------------------------------------------------
//
// CQRS: commands write state; queries read state. The two surfaces
// share NO code (they have different scaling shapes, different
// caching shapes). Commands importing query types signals a
// "command returns a projection" anti-pattern; do the read in a
// follow-up call.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_AppCommandDoesNotImportAppQuery(t *testing.T) {
	t.Parallel()

	root := internalDir(t)
	var bad []string

	for _, mod := range modulesUnderInternal(t) {
		cmdDir := filepath.Join(root, mod, "app", "command")
		walkGoFiles(t, cmdDir, false, func(path string, src []byte) {
			imports := parseImports(t, path, src)
			for _, im := range imports {
				if strings.Contains(im, "/app/query") {
					bad = append(bad, pathToSlash(path)+": imports "+im)
				}
			}
		})
	}

	if len(bad) > 0 {
		t.Fatalf("app/command/ imports app/query/ — CQRS write side can't read its own projections (ADR 0009):\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// ----------------------------------------------------------------------------
// S2: TestArch_CommandHandlersReturnResult
// ----------------------------------------------------------------------------
//
// Command handlers return either `(*Result, error)` for state-
// reporting commands or `error` for void commands. Returning a
// raw domain entity (`(*Person, error)`) leaks the aggregate into
// the wire layer; the *Result DTO is the boundary.
//
// Allow-list: handlers explicitly returning `(string, error)` for
// new-ID commands; the resource ID is canonical wire payload (not
// a domain leak).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_CommandHandlersReturnResult(t *testing.T) {
	t.Parallel()

	root := internalDir(t)
	var bad []string

	for _, mod := range modulesUnderInternal(t) {
		cmdDir := filepath.Join(root, mod, "app", "command")
		walkGoFiles(t, cmdDir, false, func(path string, src []byte) {
			_, file := parseFile(t, path, src)
			ast.Inspect(file, func(n ast.Node) bool {
				fd, ok := n.(*ast.FuncDecl)
				if !ok || fd.Name.Name != "Handle" {
					return true
				}
				if fd.Recv == nil || !isHandlerReceiver(fd.Recv) {
					return true
				}
				if fd.Type.Results == nil {
					return true
				}
				results := fd.Type.Results.List
				if len(results) == 1 {
					// error-only return — fine.
					return true
				}
				if len(results) != 2 {
					bad = append(bad, pathToSlash(path)+": Handle returns "+itoa(len(results))+" results")
					return true
				}
				// First result should be a pointer or a typed value.
				switch results[0].Type.(type) {
				case *ast.StarExpr, *ast.Ident, *ast.SelectorExpr:
					// OK
				default:
					bad = append(bad, pathToSlash(path)+": Handle first return is unusual shape")
				}
				return true
			})
		})
	}

	if len(bad) > 0 {
		t.Fatalf("command handler Handle method return shape non-canonical:\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// ----------------------------------------------------------------------------
// S3: TestArch_QueryHandlersDontMutate
// ----------------------------------------------------------------------------
//
// Query handlers MUST NOT write — no `.Add(`, `.Update*(`, `.Delete(`
// calls in app/query/ files. Reads side is for projections only.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_QueryHandlersDontMutate(t *testing.T) {
	t.Parallel()

	root := internalDir(t)
	mutRE := regexp.MustCompile(`\.(?:Add|UpdateByID|UpdateBy\w+|Delete|Insert|Save)\(`)
	var bad []string

	for _, mod := range modulesUnderInternal(t) {
		qDir := filepath.Join(root, mod, "app", "query")
		walkGoFiles(t, qDir, false, func(path string, src []byte) {
			body := stripGoComments(string(src))
			if mutRE.MatchString(body) {
				bad = append(bad, pathToSlash(path))
			}
		})
	}

	if len(bad) > 0 {
		t.Fatalf("query handler calls a mutator (.Add/.UpdateBy/.Delete) — reads MUST be side-effect-free (ADR 0009):\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// calledNames is the name of everything the code of body calls (a function or a method), comments never
// counted.
func calledNames(body *ast.BlockStmt) []string {
	var names []string
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fn := call.Fun.(type) {
		case *ast.Ident:
			names = append(names, fn.Name)
		case *ast.SelectorExpr:
			names = append(names, fn.Sel.Name)
		}
		return true
	})
	return names
}

// joinsParentTx reports whether a called name is one of the helpers that join a parent unit of work:
// pg.TxFromContext itself or the canonical wrappers addOnTx and runInTx (bare WithinTx is NOT a join, ADR
// 0067 Phase-4).
func joinsParentTx(name string) bool {
	return strings.Contains(name, "TxFromContext") || strings.Contains(name, "addOnTx") || strings.Contains(name, "runInTx")
}

// The UoW-join check reads code, not comments: a comment that names the join helper satisfies nothing, a
// call does, and a body with no call has nothing to join.
//
// arch-test:no-negative-fixture (the planted shapes are the table's own cases, parsed in-file)
func TestArch_AdaptersJoinParentUoW_ReadsCodeNotComments(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, body string
		wantCalls  bool
		wantJoins  bool
	}{
		{"a comment naming the helper, a statement that runs", `{ // runInTx TxFromContext
			return r.tx.WithinTx(ctx) }`, true, false},
		{"a comment naming the helper, nothing runs", `{ // runInTx TxFromContext
			return nil }`, false, false},
		{"a call to the helper", `{ return r.runInTx(ctx, nil) }`, true, true},
		{"a call to TxFromContext", `{ _, ok := pg.TxFromContext(ctx); _ = ok; return nil }`, true, true},
		{"a string that names the helper", `{ return r.exec("runInTx") }`, true, false},
	}
	for _, tc := range cases {
		src := "package p\nfunc (r *R) AddX(ctx context.Context) error " + tc.body + "\n"
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "x.go", src, parser.ParseComments)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		calls := calledNames(f.Decls[0].(*ast.FuncDecl).Body)
		if (len(calls) > 0) != tc.wantCalls {
			t.Errorf("%s: calls %v, want calls=%v", tc.name, calls, tc.wantCalls)
		}
		if slices.ContainsFunc(calls, joinsParentTx) != tc.wantJoins {
			t.Errorf("%s: joins=%v, want %v", tc.name, !tc.wantJoins, tc.wantJoins)
		}
	}
}
