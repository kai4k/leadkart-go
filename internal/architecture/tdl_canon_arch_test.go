// tdl_canon_arch_test.go — Fitness functions enforcing the TDL
// (ThreeDotsLabs) test-pyramid canon for domain aggregates.
//
// THE INVARIANTS:
//
//   1. Every domain aggregate exposing a Repository interface MUST
//      have a co-located <aggregate>test/ package with a
//      FakeRepository type. Per TDL Wild Workouts canon: the fake
//      lives next to the contract it implements; consumers (tests)
//      import the fake by name.
//
//   2. Every <aggregate>test.FakeRepository MUST declare a compile-
//      time interface conformance gate (`var _ X.Repository =
//      (*FakeRepository)(nil)`). Without it, interface drift goes
//      undetected at build time; tests would only fail at runtime
//      on the first method call against the missing/renamed signature.
//
//   3. Every <aggregate>test/ package MUST NOT import `sync`. Domain
//      subtree is concurrency-free per Bryan Mills GopherCon canon +
//      already enforced by TestArch_NoGoroutinesInDomain — this
//      duplicates the rule for the test packages co-located with the
//      domain. The single-test-owner pattern means each test creates
//      its own fake; no shared mutable state across tests.
//
// CANON SOURCES:
//   - ThreeDotsLabs "Go with the Domain" ch. 8: fakes (faithful impls)
//     over mocks (call-pattern coupling)
//   - Wild Workouts repo: <aggregate>test/ co-location pattern
//   - Cheney "accept interfaces, return structs": the consumer
//     (app/command/) defines the Repository interface; adapters
//     implement; tests substitute via the fake
//   - Khorikov "Unit Testing Principles" §5: prefer state-based
//     assertions over interaction-based (mock) assertions
//
// FAILURE MODES CAUGHT:
//
//   - A new aggregate ships without its fake → integration-only test
//     coverage → slow CI + missing unit-test discipline
//   - Repository interface evolves without the fake being updated →
//     runtime breakage on first .Add / .GetByID after the rename
//   - A future engineer adds sync.RWMutex to a fake → trips
//     TestArch_NoGoroutinesInDomain at next CI run OR masks a real
//     concurrency bug in domain logic
//
// arch-test:parallel-safe-file — every Test* below uses only file
//   reads + AST walks; no shared mutable state.

package architecture_test

import (
	"go/ast"
	"path"
	"slices"
	"strings"
	"testing"
)

// TestArch_EveryRepositoryHasFake asserts every domain aggregate
// that defines a Repository interface in its repository.go file has
// a co-located <aggregate>test/fake_repository.go that exports a
// FakeRepository type.
func TestArch_EveryRepositoryHasFake(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_EveryRepositoryHasFake", checkEveryRepositoryHasFake)
}

func checkEveryRepositoryHasFake(t *testing.T, root, ext string) []finding {
	t.Helper()
	have := map[string]bool{}
	repos := map[string][]byte{}
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		have[rel] = true
		// <module>/domain/<aggregate>/repository.go only; not substrate layers.
		if path.Base(rel) == "repository.go" && strings.Contains(rel, "/domain/") {
			repos[rel] = src
		}
	})
	var out []finding
	for rel, src := range repos {
		_, f := parseFile(t, rel, src)
		if !declaresRepositoryInterface(f) {
			continue
		}
		dir := path.Dir(rel)
		fake := path.Join(dir, path.Base(dir)+"test", "fake_repository.go")
		if !have[fake] {
			out = append(out, finding{rel, "Repository interface without a co-located " + fake + " (TDL canon: every Repository gets a FakeRepository)"})
		}
	}
	return append(out, vacuous(len(repos), "domain repository.go")...)
}

// TestArch_FakeRepositoryHasCompileGate asserts every
// <aggregate>test/fake_repository.go contains a compile-time interface
// conformance check of the form:
//
//	var _ <aggregate>.Repository = (*FakeRepository)(nil)
//
// Drift in the Repository interface (a method renamed, signature
// changed) breaks at build time before any test runs.
func TestArch_FakeRepositoryHasCompileGate(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_FakeRepositoryHasCompileGate", checkFakeRepositoryHasCompileGate)
}

func checkFakeRepositoryHasCompileGate(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	examined := 0
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if path.Base(rel) != "fake_repository.go" || !strings.Contains(rel, "/domain/") || !strings.HasSuffix(path.Dir(rel), "test") {
			return
		}
		examined++
		// `var _ <pkg>.Repository = (*FakeRepository)(nil)` keeps interface drift a build error.
		if !strings.Contains(string(src), "Repository = (*FakeRepository)(nil)") {
			out = append(out, finding{rel, "fake_repository.go lacks `var _ <aggregate>.Repository = (*FakeRepository)(nil)`"})
		}
	})
	return append(out, vacuous(examined, "fake_repository.go")...)
}

// TestArch_FakeRepositoryHasNoSync asserts that <aggregate>test/
// packages don't import the `sync` standard-library package. Domain
// subtree is concurrency-free by canon (Bryan Mills GopherCon 2018);
// the single-test-owner pattern means each test creates its own fake
// instance, so no shared mutable state exists across goroutines.
//
// Adding sync.RWMutex to a fake hides a real concurrency bug in the
// domain code being tested OR introduces a false-positive concurrency
// safety claim. Neither is acceptable.
func TestArch_FakeRepositoryHasNoSync(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_FakeRepositoryHasNoSync", checkFakeRepositoryHasNoSync)
}

func checkFakeRepositoryHasNoSync(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	examined := 0
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		// <aggregate>test/ packages only; the aggregate's own rule is TestArch_NoGoroutinesInDomain.
		if !strings.Contains(rel, "/domain/") || !strings.HasSuffix(path.Dir(rel), "test") {
			return
		}
		examined++
		_, f := parseFile(t, rel, src)
		if slices.Contains(importPaths(f), "sync") {
			out = append(out, finding{rel, "<aggregate>test/ imports sync — single-test-owner fakes need no sync primitives"})
		}
	})
	return append(out, vacuous(examined, "<aggregate>test file")...)
}

// declaresRepositoryInterface reports whether the supplied repository.go
// file declares an interface type named "Repository". Some
// repository.go files in the codebase declare only sentinel errors
// or value objects without an actual Repository interface — those are
// skipped by the EveryRepositoryHasFake gate.
func declaresRepositoryInterface(f *ast.File) bool {
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok || ts.Name.Name != "Repository" {
				continue
			}
			if _, ok := ts.Type.(*ast.InterfaceType); ok {
				return true
			}
		}
	}
	return false
}
