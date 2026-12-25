//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Review G4 final I-2: the lead-history keyset reads must carry the tenant predicate. The RLS policy is
// "tenant_id = current_tenant OR is_platform", an OR, so it can never become an index condition; only
// an explicit tenant_id lets the planner use the (tenant_id, lead_id, ...) indexes. Without it every
// lead-detail open scans every company's rows. Checked as the app role under RLS on the shipped SQL.
func TestLeadHistoryReads_UseTheTenantLeadIndexUnderRLS(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })

	// 20 companies x 100 leads, 20 rows per lead in each table. Foreign keys are skipped for the bulk
	// seed. The rows go back after, with their pages and statistics.
	tail := crmTail("t", 20)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO crm.call_logs (id, tenant_id, lead_id, outcome, logged_by_membership_id, logged_at, import_id, source_key)
		SELECT gen_random_uuid(), left(encode(sha256(convert_to('t' || (g % 20), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to('l' || (g % 2000), 'UTF8')), 'hex'), 32)::uuid, 'connected',
		       left(encode(sha256(convert_to('m' || (g % 7), 'UTF8')), 'hex'), 32)::uuid, now() - (g || ' minutes')::interval,
		       CASE WHEN g % 3 = 0 THEN left(encode(sha256(convert_to('i' || (g % 20), 'UTF8')), 'hex'), 32)::uuid END, CASE WHEN g % 3 = 0 THEN 'k' || g END
		FROM generate_series(1, 40000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO crm.assignment_history (id, tenant_id, lead_id, assignee_membership_id, assigned_by_membership_id, assigned_at)
		SELECT gen_random_uuid(), left(encode(sha256(convert_to('t' || (g % 20), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to('l' || (g % 2000), 'UTF8')), 'hex'), 32)::uuid,
		       left(encode(sha256(convert_to('m' || (g % 7), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to('m' || (g % 5), 'UTF8')), 'hex'), 32)::uuid, now() - (g || ' minutes')::interval
		FROM generate_series(1, 40000) g`)
	require.NoError(t, err)
	// beside the long tail of one-row companies (crmTail), which also gathers both tables' statistics
	pgtest.SeedTail(t, owner, tail, "crm.call_logs", "crm.assignment_history")

	// g = 20 lands in company 0, lead 20
	var tenantID, leadID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT left(encode(sha256(convert_to('t0', 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to('l20', 'UTF8')), 'hex'), 32)::uuid`).Scan(&tenantID, &leadID))

	pageArgs := func(st pgtest.Statement) []any {
		return st.Args(t, []any{tenantID, leadID}, map[string]any{"page_size": 51})
	}
	// the call log also reads the leads merged into this one, so it names the lead id
	mergedPageArgs := func(st pgtest.Statement) []any {
		return st.Args(t, []any{tenantID}, map[string]any{"lead_id": leadID, "page_size": 51})
	}
	// the import's keys among the company's calls: a probe of the unique key per key, never the company's calls
	keyArgs := func(st pgtest.Statement) []any {
		return st.Args(t, []any{tenantID}, map[string]any{"keys": []string{"k21", "k42", "k63", "k84", "nope"}})
	}
	for _, tc := range []struct {
		file, name, index string
		args              func(pgtest.Statement) []any
	}{
		{"sql/call_logs.sql", "ListCallLogsPageByLead", "idx_call_logs_tenant_lead_logged", mergedPageArgs},
		{"sql/assignment_history.sql", "ListAssignmentHistoryPageByLead", "idx_assignment_history_tenant_lead_assigned", pageArgs},
		{"sql/call_logs.sql", "ListCallLogIDsBySourceKeys", "uq_call_logs_source_key", keyArgs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := pgtest.ShippedStatement(t, tc.file, tc.name)
			args := tc.args(st)
			plans := map[string]func(pgx.Tx) (string, error){
				"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
				"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
			}
			for mode, plan := range plans {
				tx, err := sharedPG.Pool(t).Begin(ctx)
				require.NoError(t, err)
				rlstest.SetSessionTenant(t, ctx, tx, tenancy.ID(tenantID.String()))
				got, err := plan(tx)
				require.NoError(t, tx.Rollback(ctx))
				require.NoError(t, err)
				require.Contains(t, got, tc.index, "%s plan does not use the tenant+lead index:\n%s", mode, got)
				require.NotContains(t, got, "Seq Scan", "%s plan scans the whole table:\n%s", mode, got)
			}
		})
	}
}
