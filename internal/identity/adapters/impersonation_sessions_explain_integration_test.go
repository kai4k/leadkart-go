//go:build integration

// arch-test:no-timeout-needed — uses the shared pgtest container (per-package); pgxpool internal conn
//   timeouts + the package-level test timeout bound execution.
//
// arch-test:no-synctest — real Postgres planner; no time-dependent logic.
//
// Serial on purpose: the gate bulk-loads sessions and runs ANALYZE as the owner; the planner statistics
// are shared by every test (see keyset_explain_integration_test.go).
//
// EXPLAIN gate (production lane Task 12): the three impersonation-session reads each plan on their key.

package adapters_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// Years of sessions, nearly all ended, beside a few open ones: the reads must probe their key, never
// walk the history.
func TestImpersonationSessionReads_UseTheirIndexes(t *testing.T) {
	pool := repoFixture(t)
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// 40,000 ended sessions of 300 operators over the years, 40 open ones, live
	_, err = owner.Exec(ctx, `INSERT INTO identity.impersonation_sessions (id, operator_person_id, target_tenant_id, reason,
		operator_super_user, created_at, expires_at, ended_at, end_reason)
		SELECT md5('isx' || g)::uuid, md5('iso' || (g % 300))::uuid, md5('ist' || (g % 900))::uuid, 'support ticket ' || g, false,
		       CASE WHEN g > 40 THEN now() - (g || ' hours')::interval ELSE now() - (g || ' minutes')::interval END,
		       CASE WHEN g > 40 THEN now() - (g || ' hours')::interval + interval '30 minutes' ELSE now() + interval '4 hours' - (g || ' minutes')::interval END,
		       CASE WHEN g > 40 THEN now() - (g || ' hours')::interval + interval '10 minutes' END,
		       CASE WHEN g > 40 THEN 'ended_by_operator' END
		FROM generate_series(1, 40000) g`)
	require.NoError(t, err)
	sharedPG.GiveBack(t, pgtest.Rows{Table: "identity.impersonation_sessions",
		Where: `id IN (SELECT md5('isx' || g)::uuid FROM generate_series(1, 40000) g)`})
	sharedPG.Analyze(t, "identity.impersonation_sessions")

	// The open sessions are few by nature (four hours at most, and the janitor ends an expired one within
	// a tick): the two partial indexes cover exactly them, so either is as fair a probe as the key. What
	// the gate refuses is a walk over the ended history. The janitor's read must walk its index in order.
	const openProbe = "impersonation_sessions_pkey|idx_impersonation_sessions_operator|idx_impersonation_sessions_expiry"
	now := time.Now().UTC()
	cases := []struct {
		name, index string
		args        map[string]any
	}{
		{"GetLiveImpersonationSession", openProbe,
			map[string]any{"id": uuid.MustParse("0190a000-0000-7000-8000-0000000000aa"), "now": now}},
		{"ListLiveImpersonationSessionsByOperator", openProbe,
			map[string]any{"operator_person_id": uuid.MustParse("0190a000-0000-7000-8000-0000000000ab"), "now": now}},
		{"ListExpiredImpersonationSessions", "idx_impersonation_sessions_expiry",
			map[string]any{"now": now, "row_limit": 500}},
	}
	for _, tc := range cases {
		st := pgtest.ShippedStatement(t, "sql/impersonation_sessions.sql", tc.name)
		args := st.Args(t, nil, tc.args)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
		} {
			dbtx, err := pool.Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionPlatformLocal(t, ctx, dbtx)
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(ctx))
			require.NoError(t, err)
			usesOne := false
			for _, index := range strings.Split(tc.index, "|") {
				usesOne = usesOne || strings.Contains(got, `"Index Name": "`+index+`"`)
			}
			require.True(t, usesOne, "%s %s plan does not use %s:\n%s", tc.name, mode, tc.index, got)
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s %s plan scans the table:\n%s", tc.name, mode, got)
			require.NotContains(t, got, `"Node Type": "Sort"`, "%s %s plan sorts instead of walking the index:\n%s", tc.name, mode, got)
		}
	}
}
