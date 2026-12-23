// lint_arch_test.go — Principle P: Linting / static analysis discipline.
//
// golangci-lint v2 + gosec + revive. Gates: .golangci.yml stays canonical,
// every //nolint: has a reason, TODOs carry ticket references.

package architecture_test

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestArch_GolangciLintConfigCanonical asserts .golangci.yml uses v2 schema with
// default: standard and explicit revive + gosec + depguard.
func TestArch_GolangciLintConfigCanonical(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_GolangciLintConfigCanonical", checkGolangciLintConfigCanonical)
}

func checkGolangciLintConfigCanonical(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	path := filepath.Join(root, ".golangci.yml")
	src, err := readFileBytes(path)
	if err != nil {
		t.Fatalf("read .golangci.yml: %v", err)
	}
	body := string(src)
	add := func(m string) { out = append(out, finding{".golangci.yml", m}) }
	if !strings.Contains(body, "version: \"2\"") && !strings.Contains(body, "version: '2'") {
		add(".golangci.yml does not declare version: \"2\" (v2 schema)")
	}
	if !strings.Contains(body, "default: standard") {
		add(".golangci.yml does not enable default standard set (errcheck/govet/ineffassign/staticcheck/unused)")
	}
	required := []string{"revive", "gosec", "depguard"}
	for _, l := range required {
		if !strings.Contains(body, l) {
			add(fmt.Sprintf(".golangci.yml does not enable %s", l))
		}
	}
	if !strings.Contains(body, "github.com/jackc/pgx") {
		add(".golangci.yml depguard does not deny the pgx driver in domain/app (ADR 0047/0066)")
	}
	return out
}

// TestArch_NoNolintWithoutReason asserts every //nolint: directive has a
// trailing reason comment.
func TestArch_NoNolintWithoutReason(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoNolintWithoutReason", checkNoNolintWithoutReason)
}

func checkNoNolintWithoutReason(t *testing.T, root, ext string) []finding {
	t.Helper()
	nolintRE := regexp.MustCompile(`//\s*nolint(?::[\w,]+)?(\s|$)`)
	var out []finding
	walkSources(t, root, "internal", ext, true, func(rel string, src []byte) {
		for i, ln := range strings.Split(string(src), "\n") {
			if !nolintRE.MatchString(ln) {
				continue
			}
			tail := nolintRE.Split(ln, 2)
			if len(tail) < 2 {
				continue
			}
			// Empty, or only a stub comment: no reason was given.
			rest := strings.TrimSpace(tail[1])
			if rest == "" || strings.HasPrefix(rest, "//") && len(strings.TrimSpace(strings.TrimPrefix(rest, "//"))) < 5 {
				out = append(out, finding{key: rel, msg: "line " + itoa(i+1) + ": //nolint directive missing reason comment"})
			}
		}
	})
	return out
}

// P3 (TestArch_NoFmtPrintInProduction) — already shipped in
// observability_arch_test.go. Not redeclared here to avoid the
// duplicate symbol error; the original implementation enforces the
// same predicate (no fmt.Print* in internal/ production).

// TestArch_NoTODOWithoutTicket asserts production TODO/FIXME comments cite
// #NNN or ADR-NNNN. Strict since Task X5: no ceiling, every finding fails.
//
// Scope: production — test-file TODOs are not shipped code.
func TestArch_NoTODOWithoutTicket(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoTODOWithoutTicket", checkNoTODOWithoutTicket)
}

var (
	todoRE       = regexp.MustCompile(`(?i)\b(TODO|FIXME)\b[^:]*:?\s*(.*)$`)
	todoTicketRE = regexp.MustCompile(`(?i)(#\d+|ADR[\s-]?\d+|TRACKED IN|WAVE)`)
)

func checkNoTODOWithoutTicket(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		for i, ln := range strings.Split(string(src), "\n") {
			idx := strings.Index(ln, "//")
			if idx < 0 {
				continue
			}
			m := todoRE.FindStringSubmatch(ln[idx:])
			if m == nil || todoTicketRE.MatchString(m[2]) {
				continue
			}
			out = append(out, finding{key: rel, msg: "line " + itoa(i+1) + ": a TODO/FIXME must cite #NNN or ADR-NNNN"})
		}
	})
	return out
}
