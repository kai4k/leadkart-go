//go:build integration

// arch-test:parallel-safe — a fresh tenant per test on the shared pgtest container; every row
// the test writes carries that tenant's id, and every read filters on it.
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
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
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
			require.NoError(t, m.Deactivate("left", testNow))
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
		rows, err := reader.ListByTenant(t.Context(), uuid.MustParse(tn.String()), f, pagination.FirstPageSortValue(), uuid.Max, 100)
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

// The actor-filtered feed statement must read the (tenant_id, user_id, occurred_at_utc) index.
func TestAuditReaderPG_ActorFilterUsesTheTenantUserIndex(t *testing.T) { // serial: it ANALYZEs a shared table
	pool := repoFixture(t)
	tn, user := ids.NewV7(), ids.NewV7()
	// 3,000 rows: one company, 30 acting persons, spread over time
	_, err := pool.Exec(t.Context(), `INSERT INTO common.audit_log_entry (id, action, user_id, tenant_id, occurred_at_utc, duration_ms, succeeded, payload)
		SELECT gen_random_uuid(), 'crm.lead.assigned.v1',
		       CASE WHEN g % 30 = 0 THEN $2::uuid ELSE gen_random_uuid() END, $1::uuid,
		       now() - (g || ' minutes')::interval, 1, true, '{}'::jsonb
		FROM generate_series(1, 3000) g`, tn, user)
	require.NoError(t, err)
	_, err = pool.Exec(t.Context(), `ANALYZE common.audit_log_entry`)
	require.NoError(t, err)

	var raw []byte
	require.NoError(t, pool.QueryRow(t.Context(), fmt.Sprintf(`EXPLAIN (FORMAT JSON)
		SELECT id FROM common.audit_log_entry
		WHERE tenant_id = '%s' AND user_id = '%s'
		AND action NOT IN ('platform.scope.read', 'platform.scope.write')
		AND (occurred_at_utc, id) < ('9999-12-31T23:59:59Z'::timestamptz, 'ffffffff-ffff-ffff-ffff-ffffffffffff'::uuid)
		ORDER BY occurred_at_utc DESC, id DESC LIMIT 51`, tn, user)).Scan(&raw))
	plan := string(raw)
	require.NotContains(t, plan, `"Node Type": "Seq Scan"`, "the actor-filtered feed fell back to a sequential scan:\n%s", plan)
	require.True(t, strings.Contains(plan, "idx_audit_tenant_user_time"), "the plan does not use idx_audit_tenant_user_time:\n%s", plan)
	require.True(t, json.Valid(raw))
}
