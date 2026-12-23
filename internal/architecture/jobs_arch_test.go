// jobs_arch_test.go — Principle I: River background-job discipline.
//
// ADR 0010: river is the only job library. Jobs must declare Kind(), Timeout,
// and idempotent semantics.

package architecture_test

import (
	"regexp"
	"strings"
	"testing"
)

// TestArch_RiverJobsImplementInterface asserts river job files expose Kind() string.
// Vacuously true if no jobs/ dir exists yet.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_RiverJobsImplementInterface(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_RiverJobsImplementInterface", checkRiverJobsImplementInterface)
}

func checkRiverJobsImplementInterface(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkModuleSub(t, root, ext, "jobs", func(rel string, src []byte) {
		body := stripGoComments(string(src))
		hasKind := strings.Contains(body, "Kind() string") || strings.Contains(body, "Kind()    string")
		if !hasKind && strings.Contains(body, "river.") {
			out = append(out, finding{key: rel, msg: "river-jobs file doesn't expose Kind() string (required by river.Worker)"})
		}
	})
	return out
}

// TestArch_RiverJobsHaveTimeout asserts river workers declare an explicit Timeout.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_RiverJobsHaveTimeout(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_RiverJobsHaveTimeout", checkRiverJobsHaveTimeout)
}

func checkRiverJobsHaveTimeout(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkModuleSub(t, root, ext, "jobs", func(rel string, src []byte) {
		body := stripGoComments(string(src))
		if strings.Contains(body, "river.") && !strings.Contains(body, "Timeout(") && !strings.Contains(body, "Timeout:") {
			out = append(out, finding{key: rel, msg: "river worker missing explicit Timeout; workers can hang forever"})
		}
	})
	return out
}

// `// river:idempotent <reason>` documentation comment on the
// documentation (retry semantics require idempotent handlers).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_RiverJobsIdempotent(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_RiverJobsIdempotent", checkRiverJobsIdempotent)
}

func checkRiverJobsIdempotent(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkModuleSub(t, root, ext, "jobs", func(rel string, src []byte) {
		body := string(src)
		if strings.Contains(body, "river.") && !strings.Contains(body, "// river:idempotent") && !strings.Contains(body, "// idempotent:") {
			out = append(out, finding{key: rel, msg: "river worker missing // river:idempotent doc comment (retry assumption)"})
		}
	})
	return out
}

// TestArch_RiverQueuesScopedPerModule asserts queue names match ^[a-z]+_[a-z_]+$
// (module_purpose shape for per-module scaling).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_RiverQueuesScopedPerModule(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_RiverQueuesScopedPerModule", checkRiverQueuesScopedPerModule)
}

func checkRiverQueuesScopedPerModule(t *testing.T, root, ext string) []finding {
	t.Helper()
	queueRE := regexp.MustCompile(`(?:Queue|QueueName)\s*:\s*"([^"]+)"`)
	moduleRE := regexp.MustCompile(`^[a-z]+_[a-z_]+$`)
	var out []finding
	walkModuleSub(t, root, ext, "jobs", func(rel string, src []byte) {
		for _, m := range queueRE.FindAllStringSubmatch(string(src), -1) {
			if !moduleRE.MatchString(m[1]) {
				out = append(out, finding{key: rel, msg: "queue " + m[1] + " doesn't match ^[a-z]+_[a-z_]+$ (module_purpose)"})
			}
		}
	})
	return out
}
