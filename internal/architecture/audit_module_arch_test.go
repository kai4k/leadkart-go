package architecture_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/audit"
)

// The activity feed's module filter reads the generated column common.audit_log_entry.module, which derives it from
// a write route's first path segment. A segment the function does not list leaves the row with no module, so it drops
// out of every filtered read.
func TestArch_EveryWriteRouteHasAnAuditModule(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	sql, err := os.ReadFile(filepath.Join(root, "migrations", "20261231010001_identity_audit_module_record_ids.sql"))
	if err != nil {
		t.Fatal(err)
	}
	modules := map[string]string{}
	for _, m := range regexp.MustCompile(`WHEN '([a-z-]+)' THEN '([a-z]+)'`).FindAllStringSubmatch(string(sql), -1) {
		modules[m[1]] = m[2]
	}
	writes := 0
	routes, _ := scanAllRoutes(t)
	for _, r := range routes {
		rest, ok := strings.CutPrefix(r.Path, "/api/v1/")
		if !ok || r.Method == "GET" || r.Method == "HEAD" || r.Method == "OPTIONS" {
			continue
		}
		writes++
		segment, _, _ := strings.Cut(rest, "/")
		if module, ok := modules[segment]; !ok || !slices.Contains(audit.Modules, module) {
			t.Errorf("%s: common.audit_module gives %q no module of audit.Modules", r.Pattern, segment)
		}
	}
	if writes == 0 {
		t.Fatal("no write route scanned")
	}
}
