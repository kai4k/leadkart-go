//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; the companies are seeded by bulk statements as the schema owner,
// on t.Context().
// arch-test:raw-sql-justified — seeds 40,000 audit rows of five companies and a tail of 5,000 small companies in bulk
// statements as the schema owner (triggers off: the plan, not the trail, is under test) for realistic statistics.

package adapters_test

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// The company feed walks the index of the narrowest filter it has (company, one member, one module) under the list scan
// budget, never a Sort. A record filter walks each record on its own and the reader merges.
func TestAuditFeed_UsesItsIndexPerFilter(t *testing.T) {
	const seed = "adt"
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	companies := pgtest.Rows{Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 4) g)`, Args: []any{seed}}
	companies.Table = "common.audit_log_entry"
	sharedPG.GiveBack(t, companies, tail.Rows("common.audit_log_entry"))
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		// the gated company holds 20,000 rows of 200 members, one a minute, over 2,000 leads (ten rows each)
		`INSERT INTO common.audit_log_entry (id, occurred_at_utc, tenant_id, user_id, action, succeeded, duration_ms, payload)
		   SELECT md5($1::text || 'a' || g)::uuid, now() - (g || ' minutes')::interval,
		          md5($1::text || CASE WHEN g < 20000 THEN 0 ELSE 1 + g % 4 END)::uuid, md5($1::text || 'u' || (g % 200))::uuid,
		          'api.write', true, 1,
		          jsonb_build_object('route', CASE WHEN g % 2 = 0 THEN 'PATCH /api/v1/crm/leads/{leadId}' ELSE 'POST /api/v1/orders/{orderId}' END,
		                             'path_ids', jsonb_build_object('leadId', md5($1::text || 'l' || (g % 2000))::uuid))
		   FROM generate_series(0, 39999) g`,
		// one lead with a history far longer than a page
		`INSERT INTO common.audit_log_entry (id, occurred_at_utc, tenant_id, user_id, action, succeeded, duration_ms, payload)
		   SELECT md5($1::text || 'h' || g)::uuid, now() - (20000 + g || ' minutes')::interval, md5($1::text || 0)::uuid,
		          md5($1::text || 'u' || (g % 200))::uuid, 'api.write', true, 1,
		          jsonb_build_object('route', 'PATCH /api/v1/crm/leads/{leadId}', 'path_ids', jsonb_build_object('leadId', md5($1::text || 'heavy')::uuid))
		   FROM generate_series(0, 2999) g`,
		`ANALYZE common.audit_log_entry`,
	} {
		var args []any
		if strings.Contains(stmt, "$1") {
			args = []any{seed}
		}
		_, err := owner.Exec(ctx, stmt, args...)
		require.NoError(t, err, stmt)
	}
	pgtest.SeedTail(t, owner, tail, "common.audit_log_entry")

	tid := pgtest.Company(seed, 0)
	var member, heavy string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'u6')::uuid::text, md5($1::text || 'heavy')::uuid::text`, seed).Scan(&member, &heavy))
	now := time.Now().UTC()
	const page, keyset = 51, "ROW(occurred_at_utc, id) <"
	modes := []pgtest.PlanMode{pgtest.Custom, pgtest.Generic}

	for _, s := range []struct {
		name, statement, index string
		set                    map[string]any
	}{
		{"company", "WalkAuditEventsByTenant", "idx_audit_tenant_time", nil},
		{"module", "WalkAuditEventsByModule", "idx_audit_tenant_module_time", map[string]any{"module": "crm"}},
		{"actor", "WalkAuditEventsByActor", "idx_audit_tenant_user_time", map[string]any{"actor_person_id": member}},
	} {
		var rows []pgtest.SortGateRow
		add := func(name string, atLeast int, set map[string]any) {
			named := map[string]any{"walk_tenant": tid, "from_at": nil, "to_at": nil, "scan_budget": pagination.ScanBudget,
				"page_size": page, "has_residual": false, "cursor_at": pagination.FirstPageSortValue(), "cursor_id": uuid.Max.String()}
			if s.statement != "WalkAuditEventsByModule" {
				named["modules"] = []string{}
			}
			maps.Copy(named, s.set)
			maps.Copy(named, set)
			row := pgtest.SortGateRow{Name: s.name + "/" + name, Statement: pgtest.ShippedStatement(t, "sql/audit.sql", s.statement),
				Named: named, Tenant: tid, Modes: modes, WantIndexes: []string{s.index},
				ScanBudget: pagination.ScanBudget, StepsColumn: "scanned", PageReads: page, ScanAtLeast: atLeast,
				PlanChecks: []func(testing.TB, pgtest.PlanMode, string){func(t testing.TB, _ pgtest.PlanMode, plan string) {
					t.Helper()
					found := false
					pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
						found = found || (n.IndexName == s.index && strings.Contains(n.IndexCond, keyset))
					})
					if !found {
						t.Errorf("%q is in no Index Cond of %s (it would be read as a Filter):\n%s", keyset, s.index, plan)
					}
				}}}
			if atLeast == 0 {
				row.MinMatched = 1
			}
			if atLeast > 0 || set["has_residual"] == true {
				row.PageReads = 0 // a residual reads past the rows it drops
			}
			rows = append(rows, row)
		}
		add("as it opens", 0, nil)
		add("a later page", 0, map[string]any{"cursor_at": now.Add(-24 * time.Hour), "cursor_id": uuid.NewString()})
		to := now.Add(-24 * time.Hour)
		add("a range of days", 0, map[string]any{"from_at": now.Add(-240 * time.Hour), "to_at": to, "cursor_at": to, "cursor_id": uuid.Nil.String()})
		if s.statement != "WalkAuditEventsByModule" {
			add("modules as a filter", 0, map[string]any{"modules": []string{"crm", "tasks"}, "has_residual": true})
			if s.statement == "WalkAuditEventsByTenant" {
				add("a module that wrote nothing", pagination.ScanBudget, map[string]any{"modules": []string{"tasks", "purchase"}, "has_residual": true})
			}
		}
		t.Run(s.name, func(t *testing.T) { // arch-test:serial — shares one seeded company
			pgtest.SortGate(t, sharedPG.Pool(), rows)
		})
	}

	ids := make([]string, page)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	t.Run("the rows of a record and the page's rows by id", func(t *testing.T) { // arch-test:serial — shares one seeded company
		pgtest.SortGate(t, sharedPG.Pool(), []pgtest.SortGateRow{
			// Custom only: the reader plans this statement with the record's value
			{Name: "by record", Statement: pgtest.ShippedStatement(t, "sql/audit.sql", "ListAuditEventIDsByRecord"),
				Named: map[string]any{"tenant_id": tid, "record": heavy, "modules": []string{}, "actor_person_id": nil,
					"from_at": nil, "to_at": nil, "cursor_at": pagination.FirstPageSortValue(), "cursor_id": uuid.Max.String(), "page_size": page},
				Tenant: tid, Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_audit_tenant_record_time", "idx_audit_tenant_sub_record_time"},
				MinRows: page},
			{Name: "by id", Statement: pgtest.ShippedStatement(t, "sql/audit.sql", "ListAuditEventsByIDs"),
				Named: map[string]any{"tenant_id": tid, "ids": ids}, Tenant: tid, Modes: modes,
				WantIndexes: []string{"audit_log_entry_pkey"}},
		})
	})
}
