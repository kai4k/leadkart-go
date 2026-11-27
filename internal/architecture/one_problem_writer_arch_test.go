// arch-test:no-synctest — a purely static text scan; no goroutines, no time-bound, no DB.

package architecture_test

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The RFC 9457 problem body and the JSON writer exist once, in internal/common/httpanswer
// (review RG1-M8, FG-M4). A module's ports package that declares its own writeError, writeJSON or
// problemType is the copy that review found nine times; the next module copies the nearest one, so
// the rule is mechanical. The one exception is ports/authn, whose 401 answer carries the RFC 6750
// WWW-Authenticate challenge and a deliberately minimal body.

var ownProblemWriterRE = regexp.MustCompile(`(?m)^func\s+(writeError|writeJSON|problemType|readPageSize)\s*\(`)

// ownProblemWriters returns the writer helpers src declares itself.
func ownProblemWriters(src string) []string {
	var out []string
	for _, m := range ownProblemWriterRE.FindAllStringSubmatch(src, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestMeta_OwnProblemWriters_FindsACopy(t *testing.T) {
	t.Parallel()
	if got := ownProblemWriters("package ports\n\nfunc writeError(w http.ResponseWriter, status int, code, message string) {\n}\n\nfunc writeJSON(w http.ResponseWriter) {}\n"); strings.Join(got, ",") != "writeError,writeJSON" {
		t.Errorf("got %v, want both copies", got)
	}
	if got := ownProblemWriters("package ports\n\nfunc writeRoleResult(w http.ResponseWriter) {}\n// func writeError(\n"); len(got) != 0 {
		t.Errorf("got %v, want none for another name or a comment", got)
	}
}

// Scope: production — the rule is about the ports packages' own code; a test file may declare a
// helper of the same name for a fake server without being a second writer for the API.
// arch-test:no-negative-fixture (the guard's negative case is TestMeta_OwnProblemWriters_FindsACopy, which exercises the pure function this test applies to the real packages)
func TestArch_NoModuleKeepsItsOwnProblemWriter(t *testing.T) {
	t.Parallel()
	for _, mod := range modulesUnderInternal(t) {
		walkGoFiles(t, filepath.Join(internalDir(t), mod, "ports"), false, func(path string, src []byte) {
			if strings.Contains(filepath.ToSlash(path), "/ports/authn/") {
				return
			}
			for _, name := range ownProblemWriters(string(src)) {
				t.Errorf("%s declares its own %s: answer through internal/common/httpanswer (WriteProblem, WriteJSON, WriteFieldProblem, PageSize); a refusal with members of its own composes its envelope and writes it with httpanswer.WriteJSON", filepath.ToSlash(path), name)
			}
		})
	}
}
