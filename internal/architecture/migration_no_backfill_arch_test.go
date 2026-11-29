package architecture_test

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Pre-launch nothing is live (owner rule), so an unreleased migration backfills nothing, and a
// module's migration never reads another module's table (ADR 0001: each module owns its schema).
// Review FG-M5: 20261127200003 filled dispatch.consignment_notes.customer_lead_id from orders.orders.
// A development database that holds rows is recreated, and BFF_API_CHANGES says so.

var (
	updateTargetRE = regexp.MustCompile(`(?is)\bUPDATE\s+([a-z_][a-z0-9_]*)\.[a-z_][a-z0-9_]*\b(.*?);`)
	fromSchemaRE   = regexp.MustCompile(`(?i)\b(?:FROM|JOIN)\s+([a-z_][a-z0-9_]*)\.[a-z_][a-z0-9_]*`)
)

// crossModuleBackfills returns each UPDATE in an Up section that reads a table of another schema
// than the one it writes (a backfill from another module's table), as "target <- source".
func crossModuleBackfills(sql string) []string {
	up, _, _ := strings.Cut(sql, "-- +goose Down")
	var out []string
	for _, m := range updateTargetRE.FindAllStringSubmatch(stripSQLComments(up), -1) {
		for _, f := range fromSchemaRE.FindAllStringSubmatch(m[2], -1) {
			if strings.EqualFold(f[1], m[1]) || strings.EqualFold(f[1], "pg_catalog") || strings.EqualFold(f[1], "information_schema") {
				continue
			}
			out = append(out, strings.ToLower(m[1])+" <- "+strings.ToLower(f[1]))
		}
	}
	return out
}

func TestMeta_CrossModuleBackfills_FindsABackfillFromAnotherModule(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		sql  string
		want []string
	}{
		"the fill FG-M5 removed": {
			"-- +goose Up\nUPDATE dispatch.consignment_notes n SET customer_lead_id = o.customer_lead_id FROM orders.orders o WHERE o.id = n.order_id;\n-- +goose Down\n",
			[]string{"dispatch <- orders"},
		},
		"a fill from the module's own table": {
			"-- +goose Up\nUPDATE crm.crm_leads l SET x = y.x FROM crm.other y WHERE y.id = l.id;\n-- +goose Down\n", nil,
		},
		"a column added without a fill": {
			"-- +goose Up\nALTER TABLE dispatch.consignment_notes ADD COLUMN customer_lead_id uuid NOT NULL;\n-- +goose Down\n", nil,
		},
		"a fill in the Down section is not read": {
			"-- +goose Up\nSELECT 1;\n-- +goose Down\nUPDATE a.t SET x = 1 FROM b.u;\n", nil,
		},
	} {
		got := crossModuleBackfills(tc.sql)
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

// arch-test:no-negative-fixture (the guard's negative cases are the table of TestMeta_CrossModuleBackfills_FindsABackfillFromAnotherModule, which exercises the pure function this test applies to the real directory)
func TestArch_UnreleasedMigrationsDoNotBackfillFromAnotherModule(t *testing.T) {
	t.Parallel()
	released := map[int64]bool{}
	raw, err := readFileBytes(filepath.Join(repoRoot(t), "internal", "architecture", "testdata", "released_migrations.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if v, perr := strconv.ParseInt(strings.TrimSpace(line), 10, 64); perr == nil {
			released[v] = true
		}
	}
	entries, err := readDirSafe(migrationsDir(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		version, _, ok := strings.Cut(e.Name(), "_")
		v, perr := strconv.ParseInt(version, 10, 64)
		if !ok || perr != nil || !strings.HasSuffix(e.Name(), ".sql") || released[v] {
			continue
		}
		body, rerr := readFileBytes(filepath.Join(migrationsDir(t), e.Name()))
		if rerr != nil {
			t.Fatal(rerr)
		}
		for _, b := range crossModuleBackfills(string(body)) {
			t.Errorf("%s backfills (%s) from another module's table: pre-launch nothing is live, so add the column NOT NULL without a fill and say in docs/BFF_API_CHANGES.md that a development database is recreated", e.Name(), b)
		}
	}
}
