// cache_arch_test.go — Principle E: Cache discipline.
//
// ADR 0015 (ristretto + redis + singleflight) + ADR 0042 (five TTL profiles).
// Guards: all cache via HybridCache (key shape and tenant scope are the
// cache.Key type),
// jittered TTL profiles, singleflight stampede protection.

package architecture_test

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestArch_AllCacheCallsViaHybridCache asserts direct ristretto/redis use is
// banned outside common/cache/ (ADR 0015).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_AllCacheCallsViaHybridCache(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_AllCacheCallsViaHybridCache", checkAllCacheCallsViaHybridCache)
}

func checkAllCacheCallsViaHybridCache(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	internalRoot := filepath.Join(root, "internal")

	fxaWalk(t, ext, internalRoot, false, func(path string, src []byte) {
		slash := pathToSlash(path)
		// The substrate itself is allowed to use the raw clients.
		if strings.Contains(slash, "/common/cache/") {
			return
		}
		for _, im := range parseImports(t, path, src) {
			if im == "github.com/dgraph-io/ristretto" ||
				strings.HasPrefix(im, "github.com/dgraph-io/ristretto/") ||
				im == "github.com/redis/go-redis/v9" {
				out = append(out, finding{key: fxaKey(root, path), msg: slash + ": imports " + im})
			}
		}
	})
	return out
}

// TestArch_CacheTTLProfileExplicit asserts no cache.TTL{} literal is constructed
// outside common/cache/. Use a named profile fn (ADR 0042).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_CacheTTLProfileExplicit(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_CacheTTLProfileExplicit", checkCacheTTLProfileExplicit)
}

func checkCacheTTLProfileExplicit(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	internalRoot := filepath.Join(root, "internal")
	ttlLitRE := regexp.MustCompile(`cache\.TTL\s*\{`)

	fxaWalk(t, ext, internalRoot, false, func(path string, src []byte) {
		slash := pathToSlash(path)
		if strings.Contains(slash, "/common/cache/") {
			return
		}
		body := stripGoComments(string(src))
		if ttlLitRE.MatchString(body) {
			out = append(out, finding{key: fxaKey(root, path), msg: slash})
		}
	})
	return out
}

// TestArch_SingleflightWrapsExpensiveMisses asserts common/cache/ substrate
// references singleflight.Group. ADR 0015: prevents thundering-herd.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_SingleflightWrapsExpensiveMisses(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_SingleflightWrapsExpensiveMisses", checkSingleflightWrapsExpensiveMisses)
}

func checkSingleflightWrapsExpensiveMisses(t *testing.T, root, ext string) []finding {
	t.Helper()
	found := false
	walkSources(t, root, "internal/common/cache", ext, false, func(_ string, src []byte) {
		body := string(src)
		if strings.Contains(body, "singleflight.Group") || strings.Contains(body, "singleflight.DoChan") {
			found = true
		}
	})
	if found {
		return nil
	}
	return []finding{{key: "internal/common/cache", msg: "the cache substrate does not reference singleflight; ADR 0015 mandates stampede protection"}}
}

// TestArch_CacheInvalidationPairedWithEvent asserts cache Delete/Invalidate
// calls are in ports/subscribers/, not in write handlers.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_CacheInvalidationPairedWithEvent(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_CacheInvalidationPairedWithEvent", checkCacheInvalidationPairedWithEvent)
}

func checkCacheInvalidationPairedWithEvent(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	internalRoot := filepath.Join(root, "internal")
	invalRE := regexp.MustCompile(`\b(?:cache|facade|c)\.(?:Delete|Invalidate)\(`)

	for _, mod := range fxaModules(root) {
		modDir := filepath.Join(internalRoot, mod)
		fxaWalk(t, ext, modDir, false, func(path string, src []byte) {
			slash := pathToSlash(path)
			if strings.Contains(slash, "/ports/subscribers/") {
				return
			}
			body := stripGoComments(string(src))
			// Heuristic: a file that DEFINES a method named Invalidate
			// or Delete is itself the cache adapter, not a consumer.
			if regexp.MustCompile(`func\s*\([^)]+\)\s+(Invalidate|Delete)\(`).MatchString(body) {
				return
			}
			if invalRE.MatchString(body) {
				out = append(out, finding{key: fxaKey(root, path), msg: slash})
			}
		})
	}
	return out
}

// lineNumberAt returns the 1-indexed line number for byte offset off in src.
func lineNumberAt(src string, off int) int {
	if off > len(src) {
		off = len(src)
	}
	return strings.Count(src[:off], "\n") + 1
}
