// Fitness function for identity fix round 2, I2: the person change guard never
// waits for a second pooled connection, and the one read that makes that
// possible stays the guard's (and, since re-review 3 N1, the join's) alone.
//
// The guard (global suspension) holds a tenant authority lock and
// the person row while it re-reads the person's memberships across tenants. That
// read runs on the guard's own transaction: membership.Repository's
// ListCurrentRefsForPersonInTx opens a savepoint, turns the platform scope on,
// reads, and rolls the savepoint back, which puts the scope back. A transaction
// that can be made platform-wide from the inside is a sharp tool, so it has TWO
// callers, and nothing else switches the scope of a live transaction. The second
// (re-review 3 N1) is the join of an existing person, lockReturning: it holds the
// tenant authority lock and the person row while it re-checks that the person is
// active in no company, the guard's situation exactly.
//
// What the scan pins, on production sources:
//
//  1. ListCurrentRefsForPersonInTx is selected (called, or taken as a method
//     value) only in PersonChangeGuard.lockVerifyAndChange and in the join's
//     lockReturning. It must be selected in the guard: a guard that went back to
//     a read which opens its own connection fails this test as well as the pool
//     tests (the join's is pinned by its one-connection integration test).
//  2. Inside the guard, ListAllForPerson (the read that opens its own
//     connection) is selected only in currentMemberships, and currentMemberships
//     is called only from runOnce and never inside a function literal: the
//     guard's transactions are function literals, so that read happens before
//     any lock is taken.
//  3. The savepoint mechanism readAsPlatformOnTx is used only by the adapter's
//     ListCurrentRefsForPersonInTx.
//  4. pg.SetPlatformOnTx (the statement that turns the platform scope on) is
//     used only where a transaction is opened (pg's bindScope) and by that
//     savepoint mechanism.
//
// What it cannot see: reflection, and a platform scope set by a hand-written
// set_config statement (TestArch_GUCNamesSingleSourced covers the GUC name).
package architecture_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	onTxReadMethod    = "ListCurrentRefsForPersonInTx"
	ownConnReadMethod = "ListAllForPerson"
	guardFilePath     = "internal/identity/app/command/person_change_guard.go"
	membershipPGPath  = "internal/identity/adapters/membership_repository_pg.go"
	transactorPath    = "internal/common/pg/transactor.go"
	guardOnTxReadHome = guardFilePath + ":lockVerifyAndChange"
	// joinOnTxReadHome is the second caller (re-review 3 N1): the join of an existing person.
	joinOnTxReadHome = "internal/identity/app/command/joining_credentials.go:lockReturning"
)

// identUse is one use of a name: where it is, and whether it sits inside a
// function literal of its enclosing declaration.
type identUse struct {
	file, fn string
	inLit    bool
}

func (u identUse) at() string { return u.file + ":" + u.fn }

// usesOf lists every use of name in src (a selector x.name or a bare identifier),
// except the declaration of a function or method of that name.
func usesOf(t *testing.T, file string, src []byte, name string) []identUse {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	var out []identUse
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		var walk func(n ast.Node, inLit bool)
		walk = func(n ast.Node, inLit bool) {
			ast.Inspect(n, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.FuncLit:
					walk(x.Body, true)
					return false
				case *ast.SelectorExpr:
					if x.Sel.Name == name {
						out = append(out, identUse{file: file, fn: fd.Name.Name, inLit: inLit})
					}
					walk(x.X, inLit)
					return false
				case *ast.Ident:
					if x.Name == name {
						out = append(out, identUse{file: file, fn: fd.Name.Name, inLit: inLit})
					}
				}
				return true
			})
		}
		walk(fd.Body, false)
	}
	return out
}

// onTxPlatformReadOffences applies the four rules to production sources (path,
// slash-separated and relative to the repo root, to content).
func onTxPlatformReadOffences(t *testing.T, sources map[string][]byte) []string {
	t.Helper()
	var offences []string
	guardReads := 0
	for _, file := range slices.Sorted(maps.Keys(sources)) {
		src := sources[file]
		for _, u := range usesOf(t, file, src, onTxReadMethod) {
			switch u.at() {
			case guardOnTxReadHome:
				guardReads++
			case joinOnTxReadHome:
			default:
				offences = append(offences, u.at()+" uses "+onTxReadMethod+": only "+guardOnTxReadHome+" and "+joinOnTxReadHome+" may (it turns the platform scope on inside a live transaction)")
			}
		}
		for _, u := range usesOf(t, file, src, "readAsPlatformOnTx") {
			if u.at() != membershipPGPath+":"+onTxReadMethod {
				offences = append(offences, u.at()+" uses readAsPlatformOnTx: only the adapter's "+onTxReadMethod+" may")
			}
		}
		for _, u := range usesOf(t, file, src, "SetPlatformOnTx") {
			if u.at() != transactorPath+":bindScope" && u.at() != membershipPGPath+":readAsPlatformOnTx" {
				offences = append(offences, u.at()+" uses SetPlatformOnTx: the platform scope is set where a transaction is opened (pg.bindScope), or by readAsPlatformOnTx")
			}
		}
		if file != guardFilePath {
			continue
		}
		for _, u := range usesOf(t, file, src, ownConnReadMethod) {
			if u.fn != "currentMemberships" {
				offences = append(offences, u.at()+" uses "+ownConnReadMethod+": inside the guard only currentMemberships may (it opens a connection of its own)")
			}
		}
		for _, u := range usesOf(t, file, src, "currentMemberships") {
			if u.fn != "runOnce" || u.inLit {
				offences = append(offences, u.at()+" calls currentMemberships under the guard's transaction or outside runOnce: that read opens a connection of its own and must run before any lock is taken")
			}
		}
	}
	if _, scanned := sources[guardFilePath]; scanned && guardReads == 0 {
		offences = append(offences, guardOnTxReadHome+" does not use "+onTxReadMethod+": the guard's re-read under its locks must run on its own transaction")
	}
	return offences
}

// TestArch_PersonGuard_ReadsMembershipsOnItsOwnTransaction pins the four rules
// in this file's header.
//
// Scope: production — non-test files under internal/ and cmd/ (tests may call
// the read to exercise it).
//
// arch-test:no-negative-fixture (RED proof: TestOnTxPlatformReadScanner_FlagsEveryBypass feeds the scanner one synthetic offender per rule)
func TestArch_PersonGuard_ReadsMembershipsOnItsOwnTransaction(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	sources := map[string][]byte{}
	for _, dir := range []string{"internal", "cmd"} {
		walkGoFiles(t, filepath.Join(root, dir), false, func(path string, src []byte) {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				t.Fatalf("rel %s: %v", path, err)
			}
			sources[filepath.ToSlash(rel)] = src
		})
	}
	for _, must := range []string{guardFilePath, membershipPGPath, transactorPath} {
		if _, ok := sources[must]; !ok {
			t.Fatalf("%s was not scanned: the pin would pass on nothing", must)
		}
	}
	if offences := onTxPlatformReadOffences(t, sources); len(offences) > 0 {
		t.Errorf("%d offence(s) against the person guard's one-connection rule:\n  %s", len(offences), strings.Join(offences, "\n  "))
	}
}

// TestOnTxPlatformReadScanner_FlagsEveryBypass is the RED proof of the scan: a
// clean pair of sources passes, and each way around the rules is reported.
func TestOnTxPlatformReadScanner_FlagsEveryBypass(t *testing.T) {
	t.Parallel()
	const cleanGuard = `package command
func (g PersonChangeGuard) currentMemberships() { g.w.facts.memberships.ListAllForPerson(ctx, id) }
func (g PersonChangeGuard) runOnce() { g.currentMemberships(); g.w.locked(func() { g.lockVerifyAndChange() }) }
func (g PersonChangeGuard) lockVerifyAndChange() { g.w.facts.memberships.ListCurrentRefsForPersonInTx(ctx, id) }
`
	const cleanAdapter = `package adapters
func (r *MembershipRepository) ListCurrentRefsForPersonInTx() { readAsPlatformOnTx(ctx, tx, nil) }
func readAsPlatformOnTx() { pg.SetPlatformOnTx(ctx, sp) }
`
	const cleanPG = `package pg
func bindScope() { SetPlatformOnTx(ctx, tx) }
func SetPlatformOnTx() {}
`
	clean := func() map[string][]byte {
		return map[string][]byte{guardFilePath: []byte(cleanGuard), membershipPGPath: []byte(cleanAdapter), transactorPath: []byte(cleanPG)}
	}
	if got := onTxPlatformReadOffences(t, clean()); len(got) != 0 {
		t.Fatalf("the clean sources are reported: %v", got)
	}
	for name, tc := range map[string]struct {
		file, src string
		want      string
	}{
		"another command calls the on-transaction read": {"internal/identity/app/command/other.go",
			"package command\nfunc (h H) Handle() { h.memberships.ListCurrentRefsForPersonInTx(ctx, id) }\n", "other.go:Handle uses " + onTxReadMethod},
		"a query takes it as a method value": {"internal/identity/app/query/q.go",
			"package query\nfunc f() { read := repo.ListCurrentRefsForPersonInTx; _ = read }\n", "q.go:f uses " + onTxReadMethod},
		"the guard uses it outside lockVerifyAndChange": {guardFilePath,
			cleanGuard + "func (g PersonChangeGuard) extra() { g.w.facts.memberships.ListCurrentRefsForPersonInTx(ctx, id) }\n", ":extra uses " + onTxReadMethod},
		"the guard goes back to the read that opens its own connection": {guardFilePath,
			strings.Replace(cleanGuard, "lockVerifyAndChange() { g.w.facts.memberships.ListCurrentRefsForPersonInTx(ctx, id) }", "lockVerifyAndChange() { g.currentMemberships() }", 1),
			"lockVerifyAndChange calls currentMemberships"},
		"the guard drops the on-transaction read": {guardFilePath,
			strings.Replace(cleanGuard, "g.w.facts.memberships.ListCurrentRefsForPersonInTx(ctx, id)", "", 1), "does not use " + onTxReadMethod},
		"the guard lists memberships inside its transaction": {guardFilePath,
			strings.Replace(cleanGuard, "g.w.locked(func() { g.lockVerifyAndChange() })", "g.w.locked(func() { g.currentMemberships() })", 1) + "", "runOnce calls currentMemberships"},
		"the guard calls ListAllForPerson directly under its locks": {guardFilePath,
			strings.Replace(cleanGuard, "lockVerifyAndChange() {", "lockVerifyAndChange() { g.w.facts.memberships.ListAllForPerson(ctx, id);", 1), "lockVerifyAndChange uses " + ownConnReadMethod},
		"another adapter read borrows the savepoint mechanism": {membershipPGPath,
			cleanAdapter + "func (r *MembershipRepository) ListForTenant() { readAsPlatformOnTx(ctx, tx, nil) }\n", ":ListForTenant uses readAsPlatformOnTx"},
		"a repository switches a live transaction to the platform scope": {"internal/orders/adapters/order_repository_pg.go",
			"package adapters\nfunc (r *R) Get() { pg.SetPlatformOnTx(ctx, tx) }\n", "order_repository_pg.go:Get uses SetPlatformOnTx"},
	} {
		sources := clean()
		sources[tc.file] = []byte(tc.src)
		got := onTxPlatformReadOffences(t, sources)
		if !slices.ContainsFunc(got, func(o string) bool { return strings.Contains(o, tc.want) }) {
			t.Errorf("%s: offences = %v, want one containing %q", name, got, tc.want)
		}
	}
}
