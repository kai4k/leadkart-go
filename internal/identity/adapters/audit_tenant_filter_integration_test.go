//go:build integration

// arch-test:parallel-safe — the feed test uses a fresh tenant on the shared pgtest container; every row
// it writes carries that tenant's id, and every read filters on it. The plan gate is serial (it
// changes the shared statistics) and gives its rows back.
// arch-test:no-timeout-needed — a handful of single-statement queries on t.Context().
// arch-test:raw-sql-justified — the feed's rows are written by the audit middleware in production;
// the test inserts them directly with chosen actors, actions and times, which no repository can.
//
// SQL-CONTRACT COVERAGE (ADR 0076 A3, 5.1): the company feed filtered by actor (a membership, active
// or not), by time (from inclusive, to exclusive), both; an actor that is not the company's matches
// nothing; the platform-access rows stay out; and the actor-filtered statement reads the
// (tenant_id, user_id, occurred_at_utc) index, not the whole company's rows.

package adapters_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestAuditReaderPG_TenantFeedFilters(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)
	reader := adapters.NewAuditReaderPG(pool, tx)
	tn, other := seedTenant(t, tenants).ID(), seedTenant(t, tenants).ID()

	seed := func(tid tenant.ID, active bool) (membership.ID, uuid.UUID) {
		t.Helper()
		p := seedPerson(t, persons, "af-"+ids.NewV7().String()+"@example.test")
		m, err := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tid, membership.ID(""), testNow)
		require.NoError(t, err)
		if !active {
			require.NoError(t, m.MarkLeft("left", membership.HandoverPlan{}, testNow))
		}
		require.NoError(t, members.Add(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), m))
		return m.ID(), uuid.MustParse(p.ID().String())
	}
	activeM, activeP := seed(tn, true)
	leaverM, leaverP := seed(tn, false)
	foreignM, _ := seed(other, true)

	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	insert := func(action string, person uuid.UUID, tenantID string, at time.Time) uuid.UUID {
		t.Helper()
		id := ids.NewV7()
		_, err := pool.Exec(t.Context(), `INSERT INTO common.audit_log_entry (id, action, user_id, tenant_id, occurred_at_utc, duration_ms, succeeded, payload)
			VALUES ($1, $2, $3, $4, $5, 1, true, '{}'::jsonb)`, id, action, person, tenantID, at)
		require.NoError(t, err)
		return id
	}
	a1 := insert("crm.lead.assigned.v1", activeP, tn.String(), t0)
	a2 := insert("crm.lead.stage_changed.v1", activeP, tn.String(), t0.Add(24*time.Hour))
	l1 := insert("orders.quotation.created.v1", leaverP, tn.String(), t0.Add(time.Hour))
	l2 := insert("orders.order.confirmed.v1", leaverP, tn.String(), t0.Add(48*time.Hour))
	elsewhere := insert("crm.lead.assigned.v1", activeP, other.String(), t0) // the same person's row in another company
	staff := insert(audit.ActionPlatformScopeRead, activeP, tn.String(), t0.Add(2*time.Hour))
	_ = elsewhere

	list := func(f audit.TenantFilter) []uuid.UUID {
		t.Helper()
		rows, _, err := reader.ListByTenant(t.Context(), uuid.MustParse(tn.String()), f, pagination.FirstPageSortValue(), uuid.Max, 100)
		require.NoError(t, err)
		out := make([]uuid.UUID, 0, len(rows))
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return out
	}
	mid := func(m membership.ID) uuid.UUID { return uuid.MustParse(m.String()) }

	require.ElementsMatch(t, []uuid.UUID{a1, a2, l1, l2}, list(audit.TenantFilter{}), "no filter: the company's rows, without the platform-access row or another company's")
	require.NotContains(t, list(audit.TenantFilter{}), staff)
	require.Equal(t, []uuid.UUID{a2, a1}, list(audit.TenantFilter{ActorMembershipID: mid(activeM)}), "what an active member did, newest first, in this company only")
	require.Equal(t, []uuid.UUID{l2, l1}, list(audit.TenantFilter{ActorMembershipID: mid(leaverM)}), "an inactive member's actions are still returned")
	require.Empty(t, list(audit.TenantFilter{ActorMembershipID: mid(foreignM)}), "a member of another company matches nothing")
	require.Empty(t, list(audit.TenantFilter{ActorMembershipID: ids.NewV7()}), "an unknown member matches nothing")
	require.Equal(t, []uuid.UUID{l1}, list(audit.TenantFilter{From: t0.Add(time.Hour), To: t0.Add(2 * time.Hour)}), "from is inclusive, to exclusive")
	require.ElementsMatch(t, []uuid.UUID{a2, l2}, list(audit.TenantFilter{From: t0.Add(24 * time.Hour)}))
	require.Equal(t, []uuid.UUID{l1}, list(audit.TenantFilter{ActorMembershipID: mid(leaverM), To: t0.Add(2 * time.Hour)}), "actor and time combine")
}

// The actor-filtered feed statement, as it ships (WalkAuditEventsByActor, planned for one member's
// person), must read the (tenant_id, user_id, occurred_at_utc) index.
func TestAuditReaderPG_ActorFilterUsesTheTenantUserIndex(t *testing.T) { // serial: it ANALYZEs a shared table
	pool := repoFixture(t)
	tn, member, user := ids.NewV7(), ids.NewV7(), ids.NewV7()
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	// the rows, their pages and their statistics go back with the test
	sharedPG.GiveBack(t, pgtest.Rows{Table: "common.audit_log_entry", Where: "tenant_id = $1::uuid OR tenant_id IN (SELECT md5('af' || k)::uuid FROM generate_series(1, 30) k)", Args: []any{tn}},
		pgtest.Rows{Table: "identity.tenant_memberships", Where: "id = $1::uuid OR tenant_id IN (SELECT md5('af' || k)::uuid FROM generate_series(1, 30) k)", Args: []any{member}})
	// 3,000 rows: one company, 30 acting persons, spread over time; the member asked for is one of them.
	// Beside it thirty other companies of 1,000 rows by 100 acting members each: the company is a small
	// part of the log, a person acts many times (with one actor per row, every person's rows looked like
	// one row, and the person's own index across companies tied with the company's), and the member is
	// resolved through memberships that look like production's too.
	for _, stmt := range []string{
		`SET session_replication_role = replica`, // no foreign keys: the rows are the statistics, not the graph
		`INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at) VALUES ($3::uuid, $2::uuid, $1::uuid, 'active', now())`,
		`INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at)
		 SELECT gen_random_uuid(), gen_random_uuid(), md5('af' || (g % 30 + 1))::uuid, 'active', now() FROM generate_series(1, 3000) g`,
		`INSERT INTO common.audit_log_entry (id, action, user_id, tenant_id, occurred_at_utc, duration_ms, succeeded, payload)
		 SELECT gen_random_uuid(), 'crm.lead.assigned.v1', md5('afm' || (g % 3000))::uuid, md5('af' || (g % 30 + 1))::uuid,
		        now() - (g || ' minutes')::interval, 1, true, '{}'::jsonb
		 FROM generate_series(1, 30000) g`,
		`INSERT INTO common.audit_log_entry (id, action, user_id, tenant_id, occurred_at_utc, duration_ms, succeeded, payload)
		 SELECT gen_random_uuid(), 'crm.lead.assigned.v1',
		        CASE WHEN g % 30 = 0 THEN $2::uuid ELSE md5('afa' || (g % 30))::uuid END, $1::uuid,
		        now() - (g || ' minutes')::interval, 1, true, '{}'::jsonb
		 FROM generate_series(1, 3000) g`,
	} {
		var args []any
		if strings.Contains(stmt, "$1") {
			args = []any{tn, user}
		}
		if strings.Contains(stmt, "$3") {
			args = append(args, member)
		}
		_, err = owner.Exec(t.Context(), stmt, args...)
		require.NoError(t, err, stmt)
	}
	// as the owner: the application role does not own the table, and PostgreSQL skips its ANALYZE with
	// only a warning, which left the plan to whatever statistics an earlier test had left behind
	sharedPG.Analyze(t, "common.audit_log_entry", "identity.tenant_memberships")

	st := pgtest.ShippedStatement(t, "sql/audit.sql", "WalkAuditEventsByActor")
	args := st.Args(t, nil, map[string]any{
		"walk_tenant": tn.String(), "actor_person_id": user.String(), "modules": []string{}, "from_at": nil, "to_at": nil,
		"cursor_at": pagination.FirstPageSortValue(), "cursor_id": uuid.Max.String(), "has_residual": true, "scan_budget": pagination.ScanBudget, "page_size": 51,
	})
	// the reader runs under platform scope (the table has no RLS; the member is resolved through RLS'd memberships)
	dbtx, err := pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = dbtx.Rollback(context.WithoutCancel(t.Context())) }()
	rlstest.SetSessionPlatformLocal(t, t.Context(), dbtx)
	plan, err := st.Plan(t.Context(), dbtx, args...)
	require.NoError(t, err)
	require.NotContains(t, plan, `"Node Type": "Seq Scan"`, "the actor-filtered feed fell back to a sequential scan:\n%s", plan)
	require.Contains(t, pgtest.IndexNames(plan), "idx_audit_tenant_user_time", "the plan does not use idx_audit_tenant_user_time:\n%s", plan)
}
