//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062, ADR 0038): the keyset list of the company's bank accounts
// is planned under RLS with realistic statistics.
//
// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts + package-level
//   `task ci:test:int -timeout=15m` bound execution.
//
// arch-test:raw-sql-justified — seeds 50,000 accounts as the schema owner (FK triggers off: the plan, not the tenant
//   graph, is under test) and plans the SHIPPED list statement.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// The list walks idx_companysettings_bank_accounts_tenant in order (no sort, no scan) under a custom and a
// generic plan, with realistic statistics (5 companies, 10,000 accounts each: far more than any real company,
// beside 5,000 companies of one account).
func TestBankAccounts_List_UsesItsIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one account
	tail := pgtest.Tail{Seed: "ba", From: 5, To: 5004, Each: 1, Like: pgtest.Company("ba", 0)}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "companysettings.bank_accounts", Where: `tenant_id IN (SELECT md5('ba' || g)::uuid FROM generate_series(0, 4) g)`},
		tail.Rows("companysettings.bank_accounts"))
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO companysettings.bank_accounts (id, tenant_id, name, bank, branch, ifsc, account_number, active, created_at, updated_at, created_by_membership_id)
		SELECT gen_random_uuid(), md5('ba' || (g % 5))::uuid, 'Account ' || g, 'HDFC Bank', '', 'HDFC0000123', '50100012345678', true,
		       now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		FROM generate_series(1, 50000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "companysettings.bank_accounts") // and analysed
	var tid uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('ba1')::uuid`).Scan(&tid))

	st := pgtest.ShippedStatement(t, "sql/bank_accounts.sql", "ListBankAccountsPage")
	args := st.Args(t, nil, map[string]any{
		"tenant_id": tid.String(), "has_cursor": true, "cursor_created_at": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
		"cursor_id": uuid.NewString(), "row_limit": 51,
	})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
		"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
	} {
		dbtx, err := pool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, dbtx, tid.String())
		got, err := plan(dbtx)
		require.NoError(t, dbtx.Rollback(ctx))
		require.NoError(t, err)
		require.Equal(t, []string{"idx_companysettings_bank_accounts_tenant"}, pgtest.IndexNames(got), "%s plan reads another index:\n%s", mode, got)
		require.NotContains(t, got, `"Node Type": "Sort"`, "%s plan sorts instead of walking the index in order:\n%s", mode, got)
		require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s plan scans the table:\n%s", mode, got)
	}
}
