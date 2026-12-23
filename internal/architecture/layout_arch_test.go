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
	runGate(t, "TestArch_EveryModuleHasFourLayers", checkEveryModuleHasFourLayers)
}

func checkEveryModuleHasFourLayers(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	canonical := map[string]struct{}{
		"domain":            {},
		"app":               {},
		"ports":             {},
		"adapters":          {},
		"integrationevents": {},
	}

	internalRoot := filepath.Join(root, "internal")

	for _, mod := range fxaModules(root) {
		modDir := filepath.Join(internalRoot, mod)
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
			out = append(out, finding{key: mod + "/" + name, msg: "non-canonical dir"})
		}
	}
	return out
}

// TestArch_EveryAggregateDirHasCanonicalFiles asserts every domain/<agg>/ dir
// contains at least one non-test .go file.
func TestArch_EveryAggregateDirHasCanonicalFiles(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_EveryAggregateDirHasCanonicalFiles", checkEveryAggregateDirHasCanonicalFiles)
}

func checkEveryAggregateDirHasCanonicalFiles(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	internalRoot := filepath.Join(root, "internal")

	for _, mod := range fxaModules(root) {
		domainDir := filepath.Join(internalRoot, mod, "domain")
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
				if strings.HasSuffix(sub.Name(), ext) &&
					!strings.HasSuffix(sub.Name(), "_test"+ext) {
					hasGo = true
					break
				}
			}
			if !hasGo {
				out = append(out, finding{key: mod + "/domain/" + aggName, msg: "empty aggregate dir"})
			}
		}
	}
	return out
}

// TestArch_PgAdapterFilenamePattern asserts *_repository*.go files in adapters/
// follow the *_repository_pg.go convention.
func TestArch_PgAdapterFilenamePattern(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_PgAdapterFilenamePattern", checkPgAdapterFilenamePattern)
}

func checkPgAdapterFilenamePattern(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, true, func(rel string, _ []byte) {
		mod, rest, ok := internalModuleOf(goModule + rel)
		name, direct := strings.CutPrefix(rest, "adapters/")
		if !ok || mod == "common" || mod == "architecture" || !direct || strings.Contains(name, "/") || !strings.Contains(name, "_repository") {
			return
		}
		if !strings.HasSuffix(name, "_repository_pg.go") &&
			!strings.HasSuffix(name, "_repository_pg_test.go") &&
			!strings.HasSuffix(name, "_repository_pg_integration_test.go") &&
			// EXPLAIN-under-RLS test gates (ADR 0038): the file EXPLAINs a query routed
			// through the repository; it is not itself the adapter.
			!strings.HasSuffix(name, "_repository_explain_integration_test.go") {
			out = append(out, finding{key: rel, msg: "repository adapter doesn't follow the *_repository_pg.go convention"})
		}
	})
	return out
}

// TestArch_SqlcGeneratedFilesUnderAdaptersDb asserts *.sql.go files only
// exist under <module>/adapters/db/.
func TestArch_SqlcGeneratedFilesUnderAdaptersDb(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_SqlcGeneratedFilesUnderAdaptersDb", checkSqlcGeneratedFilesUnderAdaptersDb)
}

func checkSqlcGeneratedFilesUnderAdaptersDb(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, true, func(rel string, _ []byte) {
		mod, rest, ok := internalModuleOf(goModule + rel)
		if ok && mod != "common" && mod != "architecture" && strings.HasSuffix(rel, ".sql.go") && !under(rest, "adapters/db") {
			out = append(out, finding{key: rel, msg: "*.sql.go outside <module>/adapters/db/; relocate or rename"})
		}
	})
	return out
}

// TestArch_IntegrationTestSuffix asserts *_integration_test.go files carry
// //go:build integration. Bidirectional: suffix ↔ build tag.
func TestArch_IntegrationTestSuffix(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_IntegrationTestSuffix", checkIntegrationTestSuffix)
}

func checkIntegrationTestSuffix(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	fxaWalk(t, ext, filepath.Join(root, "internal"), true, func(path string, src []byte) {
		hasTag := strings.Contains(string(src), "//go:build integration")
		if strings.HasSuffix(pathToSlash(path), "_integration_test.go") && !hasTag {
			out = append(out, finding{key: fxaKey(root, path), msg: "filename promises integration, lacks //go:build integration"})
		}
	})
	return out
}

// TestArch_EveryHandlerHasTestFile asserts every *Handler struct in app/command/ and
// app/query/ has a sibling *_test.go or is referenced from a test file in its package.
// app/query joined the gate at Task 0.4; strict since Task X5.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_EveryHandlerHasTestFile(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_EveryHandlerHasTestFile", checkEveryHandlerHasTestFile)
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
	runGate(t, "TestArch_EveryDomainPackageHasTests", checkEveryDomainPackageHasTests)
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
	runGate(t, "TestArch_AppFilesUnder400Lines", checkAppFilesUnder400Lines)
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
	runGate(t, "TestArch_TestFakesInTestPackage", checkTestFakesInTestPackage)
}

func checkTestFakesInTestPackage(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if strings.Contains(rel, "test/") {
			return
		}
		for _, ln := range strings.Split(stripGoComments(string(src)), "\n") {
			fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(ln), "type "))
			if !strings.HasPrefix(strings.TrimSpace(ln), "type ") || len(fields) < 1 {
				continue
			}
			if name := fields[0]; strings.HasPrefix(name, "Fake") || strings.HasPrefix(name, "Stub") || strings.HasPrefix(name, "Mock") {
				out = append(out, finding{key: rel + ":" + name, msg: "Fake*/Stub*/Mock* type in a production file; move to <module>test/ or _test.go"})
			}
		}
	})
	return out
}
