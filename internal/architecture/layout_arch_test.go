// layout_arch_test.go — Principle T: Folder + file conventions.
//
// TDL Wild Workouts canonical module shape: domain/<agg>/, app/command/,
// app/query/, ports/, adapters/sql+db/, integrationevents/, <module>test/.
// Drift signals an invented architectural idiom.

package architecture_test

import (
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestArch_EveryModuleHasFourLayers asserts every module has only canonical
// top-level dirs: domain, app, ports, adapters, integrationevents, <module>test/.
func TestArch_EveryModuleHasFourLayers(t *testing.T) {
	t.Parallel()

	canonical := map[string]struct{}{
		"domain":            {},
		"app":               {},
		"ports":             {},
		"adapters":          {},
		"integrationevents": {},
	}

	root := internalDir(t)
	var bad []string

	for _, mod := range modulesUnderInternal(t) {
		modDir := filepath.Join(root, mod)
		entries, err := readDirSafe(modDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			name := e.Name()
			if _, ok := canonical[name]; ok {
				continue
			}
			// <module>test/ is the canonical fakes location.
			if name == mod+"test" {
				continue
			}
			bad = append(bad, mod+"/"+name)
		}
	}

	if len(bad) > 0 {
		t.Fatalf("non-canonical top-level dir under internal/<module>/ (TDL Wild Workouts):\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// TestArch_EveryAggregateDirHasCanonicalFiles asserts every domain/<agg>/ dir
// contains at least one non-test .go file.
func TestArch_EveryAggregateDirHasCanonicalFiles(t *testing.T) {
	t.Parallel()

	root := internalDir(t)
	var bad []string

	for _, mod := range modulesUnderInternal(t) {
		domainDir := filepath.Join(root, mod, "domain")
		entries, err := readDirSafe(domainDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			aggName := e.Name()
			aggDir := filepath.Join(domainDir, aggName)
			subEntries, _ := readDirSafe(aggDir)
			// Accept ANY .go file (non-test) as the entry-point. The
			// project convention is loose — aggregates name their
			// root-shape file by purpose (family.go for refreshtoken,
			// checker.go for passwordpolicy, etc.).
			hasGo := false
			for _, sub := range subEntries {
				if sub.IsDir() {
					continue
				}
				if strings.HasSuffix(sub.Name(), ".go") &&
					!strings.HasSuffix(sub.Name(), "_test.go") {
					hasGo = true
					break
				}
			}
			if !hasGo {
				bad = append(bad, mod+"/domain/"+aggName)
			}
		}
	}

	if len(bad) > 0 {
		t.Fatalf("aggregate dir contains no non-test .go file (empty package):\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// TestArch_PgAdapterFilenamePattern asserts *_repository*.go files in adapters/
// follow the *_repository_pg.go convention.
func TestArch_PgAdapterFilenamePattern(t *testing.T) {
	t.Parallel()

	root := internalDir(t)
	var bad []string

	for _, mod := range modulesUnderInternal(t) {
		adapterDir := filepath.Join(root, mod, "adapters")
		entries, err := readDirSafe(adapterDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if !strings.Contains(name, "_repository") {
				continue
			}
			if !strings.HasSuffix(name, "_repository_pg.go") &&
				!strings.HasSuffix(name, "_repository_pg_test.go") &&
				!strings.HasSuffix(name, "_repository_pg_integration_test.go") &&
				// EXPLAIN-under-RLS test gates (ADR 0038) — the file
				// EXPLAINs a query routed through the repository; it is
				// not itself the adapter. Same dir for proximity.
				!strings.HasSuffix(name, "_repository_explain_integration_test.go") {
				bad = append(bad, mod+"/adapters/"+name)
			}
		}
	}

	if len(bad) > 0 {
		t.Fatalf("repository adapter doesn't follow *_repository_pg.go convention:\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// TestArch_SqlcGeneratedFilesUnderAdaptersDb asserts *.sql.go files only
// exist under <module>/adapters/db/.
func TestArch_SqlcGeneratedFilesUnderAdaptersDb(t *testing.T) {
	t.Parallel()

	root := internalDir(t)
	var bad []string

	for _, mod := range modulesUnderInternal(t) {
		modDir := filepath.Join(root, mod)
		walkGoFiles(t, modDir, true, func(path string, _ []byte) {
			if !strings.HasSuffix(path, ".sql.go") {
				return
			}
			if !strings.Contains(pathToSlash(path), "/adapters/db/") {
				bad = append(bad, pathToSlash(path))
			}
		})
	}

	if len(bad) > 0 {
		t.Fatalf("*.sql.go file outside <module>/adapters/db/ — relocate or rename:\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// TestArch_IntegrationTestSuffix asserts *_integration_test.go files carry
// //go:build integration. Bidirectional: suffix ↔ build tag.
//
// arch-test:no-negative-fixture (rule is stdlib idiom).
func TestArch_IntegrationTestSuffix(t *testing.T) {
	t.Parallel()

	var mismatched []string
	walkGoFiles(t, internalDir(t), true, func(path string, src []byte) {
		body := string(src)
		hasTag := strings.Contains(body, "//go:build integration")
		hasSuffix := strings.HasSuffix(pathToSlash(path), "_integration_test.go")
		if hasSuffix && !hasTag {
			mismatched = append(mismatched, pathToSlash(path)+" — filename promises integration, lacks //go:build integration")
		}
	})

	if len(mismatched) > 0 {
		t.Errorf("filename / build-tag mismatch — every `*_integration_test.go` file MUST carry `//go:build integration` (Go 1.17+ `//go:build` syntax; cmd/go docs §Build constraints):")
		for _, m := range mismatched {
			t.Logf("  %s", m)
		}
	}
}

// TestArch_EveryHandlerHasTestFile asserts every *Handler struct in app/command/ and
// app/query/ has a sibling *_test.go or is referenced from a test file in its package.
// Ratcheted (Task 0.4): app/query joined the gate with its gaps listed.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_EveryHandlerHasTestFile(t *testing.T) {
	t.Parallel()
	runRatchetedGate(t, "TestArch_EveryHandlerHasTestFile", checkEveryHandlerHasTestFile)
}

func checkEveryHandlerHasTestFile(t *testing.T, root, ext string) []finding {
	t.Helper()
	type file struct {
		rel string
		src string
	}
	byDir := map[string][]file{}
	walkSources(t, root, "internal", ext, true, func(rel string, src []byte) {
		mod, rest, ok := internalModuleOf(goModule + rel)
		if !ok || mod == "common" || mod == "architecture" {
			return
		}
		if !under(rest, "app/command") && !under(rest, "app/query") {
			return
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		byDir[dir] = append(byDir[dir], file{rel: rel, src: string(src)})
	})
	var out []finding
	for _, files := range byDir {
		tests := map[string]string{}
		for _, f := range files {
			if strings.HasSuffix(f.rel, "_test.go") {
				tests[f.rel] = f.src
			}
		}
		for _, f := range files {
			if strings.HasSuffix(f.rel, "_test.go") {
				continue
			}
			name := firstHandlerName(stripGoComments(f.src))
			if name == "" {
				continue
			}
			if _, ok := tests[strings.TrimSuffix(f.rel, ".go")+"_test.go"]; ok {
				continue
			}
			covered := false
			for _, src := range tests {
				if strings.Contains(src, name) {
					covered = true
					break
				}
			}
			if !covered {
				out = append(out, finding{key: f.rel, msg: "no test file references " + name})
			}
		}
	}
	return out
}

// firstHandlerName returns the name of the first `…Handler struct` declared in body, or "".
func firstHandlerName(body string) string {
	for _, ln := range strings.Split(body, "\n") {
		i := strings.Index(ln, "Handler struct")
		if i <= 0 {
			continue
		}
		before := strings.TrimSpace(ln[:i])
		if j := strings.LastIndex(before, " "); j >= 0 {
			return before[j+1:] + "Handler"
		}
		return before + "Handler"
	}
	return ""
}

// TestArch_EveryDomainPackageHasTests fails on a package under internal/*/domain with
// production code and no test file (design §4.11 M6). A test-helper package (its base name ends in
// "test": the fakes of a domain package, such as suppliertest) is the tests' own code and is not
// held to it, as the kernel lists hold pg/rlstest and the other helpers.
func TestArch_EveryDomainPackageHasTests(t *testing.T) {
	t.Parallel()
	runRatchetedGate(t, "TestArch_EveryDomainPackageHasTests", checkEveryDomainPackageHasTests)
}

func checkEveryDomainPackageHasTests(t *testing.T, root, ext string) []finding {
	t.Helper()
	code, tested := map[string]bool{}, map[string]bool{}
	walkSources(t, root, "internal", ext, true, func(rel string, _ []byte) {
		mod, rest, ok := internalModuleOf(goModule + rel)
		if !ok || mod == "common" || !under(rest, "domain") {
			return
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		if strings.HasSuffix(path.Base(dir), "test") {
			return
		}
		if strings.HasSuffix(rel, "_test.go") {
			tested[dir] = true
		} else {
			code[dir] = true
		}
	})
	var out []finding
	for dir := range code {
		if !tested[dir] {
			out = append(out, finding{key: dir, msg: "a domain package is tested"})
		}
	}
	return out
}

// appFileLineBudget is the most lines a scoped app file may hold.
const appFileLineBudget = 400

// TestArch_AppFilesUnder400Lines fails on a production file over 400 lines among
// internal/identity/app/command/login*.go (design §4.5): the lockout rule moved into the
// domain, and the handler that is left is orchestration.
func TestArch_AppFilesUnder400Lines(t *testing.T) {
	t.Parallel()
	runRatchetedGate(t, "TestArch_AppFilesUnder400Lines", checkAppFilesUnder400Lines)
}

func checkAppFilesUnder400Lines(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal/identity/app/command", ext, false, func(rel string, src []byte) {
		if filepath.ToSlash(filepath.Dir(rel)) != "internal/identity/app/command" || !strings.HasPrefix(filepath.Base(rel), "login") {
			return
		}
		if n := strings.Count(string(src), "\n"); n > appFileLineBudget {
			out = append(out, finding{key: rel, msg: "over " + strconv.Itoa(appFileLineBudget) + " lines (" + strconv.Itoa(n) + ")"})
		}
	})
	return out
}

// TestArch_TestFakesInTestPackage asserts Fake*/Stub*/Mock* types live in
// <module>test/ or _test.go files, not production code.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_TestFakesInTestPackage(t *testing.T) {
	t.Parallel()

	root := internalDir(t)
	var bad []string

	walkGoFiles(t, root, false, func(path string, src []byte) {
		slash := pathToSlash(path)
		if strings.HasSuffix(slash, "_test.go") {
			return
		}
		if strings.Contains(slash, "test/") {
			return
		}
		body := stripGoComments(string(src))
		for _, ln := range strings.Split(body, "\n") {
			ln = strings.TrimSpace(ln)
			if !strings.HasPrefix(ln, "type ") {
				continue
			}
			rest := strings.TrimPrefix(ln, "type ")
			fields := strings.Fields(rest)
			if len(fields) < 1 {
				continue
			}
			name := fields[0]
			if strings.HasPrefix(name, "Fake") || strings.HasPrefix(name, "Stub") ||
				strings.HasPrefix(name, "Mock") {
				bad = append(bad, slash+": "+name)
			}
		}
	})

	if len(bad) > 0 {
		t.Fatalf("Fake*/Stub*/Mock* type in production file (move to <module>test/ or _test.go):\n  %s",
			strings.Join(bad, "\n  "))
	}
}
