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
//
// arch-test:no-negative-fixture (the plant is in TestAuditModuleGate_NamesItsPlant, which runs this same check)
func TestArch_EveryWriteRouteHasAnAuditModule(t *testing.T) {
	t.Parallel()
	sql, err := os.ReadFile(filepath.Join(repoRoot(t), "migrations", "20261231010001_identity_audit_module_record_ids.sql"))
	if err != nil {
		t.Fatal(err)
	}
	var writes []routeKey
	routes, _ := scanAllRoutes(t)
	for _, r := range routes {
		if r.Method != "GET" && r.Method != "HEAD" && r.Method != "OPTIONS" && strings.HasPrefix(r.Path, "/api/v1/") {
			writes = append(writes, routeKey{r.Method, r.Path})
		}
	}
	if len(writes) == 0 {
		t.Fatal("no write route scanned")
	}
	for _, w := range writeRoutesWithoutAuditModule(string(sql), writes) {
		t.Errorf("%s %s: common.audit_module gives its first segment no module of audit.Modules", w.method, w.path)
	}
}

func TestAuditModuleGate_NamesItsPlant(t *testing.T) {
	t.Parallel()
	listed, unlisted := routeKey{"POST", "/api/v1/listed/{id}"}, routeKey{"POST", "/api/v1/unlisted"}
	got := writeRoutesWithoutAuditModule("WHEN 'listed' THEN '"+audit.Modules[0]+"'", []routeKey{listed, unlisted})
	if !slices.Equal(got, []routeKey{unlisted}) {
		t.Fatalf("refused %v, want only %v", got, unlisted)
	}
}

type routeKey struct{ method, path string }

// writeRoutesWithoutAuditModule answers the write routes whose first segment the migration's CASE maps to no
// module of audit.Modules.
func writeRoutesWithoutAuditModule(sql string, writes []routeKey) []routeKey {
	modules := map[string]string{}
	for _, m := range regexp.MustCompile(`WHEN '([a-z-]+)' THEN '([a-z]+)'`).FindAllStringSubmatch(sql, -1) {
		modules[m[1]] = m[2]
	}
	var out []routeKey
	for _, w := range writes {
		segment, _, _ := strings.Cut(strings.TrimPrefix(w.path, "/api/v1/"), "/")
		if module, ok := modules[segment]; !ok || !slices.Contains(audit.Modules, module) {
			out = append(out, w)
		}
	}
	return out
}
