//go:build integration

// arch-test:raw-sql-justified — a bulk seed of thousands of pending permission requests is only
// practical as set-based SQL; the rows are written as the owner, past the foreign keys, exactly like
// the other realistic-company seeds of the Home perf test.

package main

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// perfRequesters file three pending permission requests each: 2,100 wait, far more than a Home that
// walked the queue could afford (review FG-I1).
const perfRequesters = 700

// seedPerfApprovals files the pending requests and gathers statistics as the owner (as autovacuum
// does), so the planner sees a real queue.
func seedPerfApprovals(t *testing.T, f e2eFixture, tenantID string) {
	t.Helper()
	cfg := f.Pool.Config().ConnConfig.Copy()
	cfg.User, cfg.Password = "leadkart", "leadkart_test"
	conn, err := pgx.ConnectConfig(t.Context(), cfg)
	require.NoError(t, err)
	defer func() { _ = conn.Close(t.Context()) }()
	for i, step := range []struct {
		sql  string
		args []any
	}{
		{sql: `SET session_replication_role = replica`},
		{`INSERT INTO identity.persons (id, email, first_name, last_name, password_hash, security_stamp, created_at)
		    SELECT md5('perf-req-p' || g)::uuid, 'perf-req-' || g || '@perf.test', 'Req', 'Uester' || g, '$argon2id$v=19$m=65536,t=3,p=1$abcd$efgh', gen_random_uuid(), now()
		    FROM generate_series(1, $1::int) g`, []any{perfRequesters}},
		{`INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at)
		    SELECT md5('perf-req-m' || g)::uuid, md5('perf-req-p' || g)::uuid, $1::uuid, 'active', now() - interval '400 days'
		    FROM generate_series(1, $2::int) g`, []any{tenantID, perfRequesters}},
		{`INSERT INTO identity.permission_requests (id, tenant_id, requester_membership_id, permission_constant, duration_days, reason, state, created_at, updated_at)
		    SELECT gen_random_uuid(), $1::uuid, md5('perf-req-m' || g)::uuid, p.name, 7, 'needed for the quarterly close', 'pending',
		           now() - ((g * 3 + p.k) * interval '7 minutes'), now()
		    FROM generate_series(1, $2::int) g
		    CROSS JOIN (VALUES ('crm.leads.read', 0), ('crm.leads.read_all', 1), ('crm.leads.assign', 2)) AS p(name, k)`, []any{tenantID, perfRequesters}},
		{sql: `ANALYZE identity.persons`},
		{sql: `ANALYZE identity.tenant_memberships`},
		{sql: `ANALYZE identity.permission_requests`},
	} {
		_, err = conn.Exec(t.Context(), step.sql, step.args...)
		require.NoError(t, err, "seed approvals step %d", i)
	}
}
