//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:serial — seeds rows in the table every later gate reads statistics of.
// arch-test:raw-sql-justified — seeds 50,000 companies in one statement as the schema owner and reads the
// plan of the SHIPPED statement text (read out of the sqlc file); the repositories insert one aggregate
// at a time.

package adapters_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// RW3-1: the statement that names the companies of a page is a primary-key probe per id under a custom
// and a generic plan, on a realistically sized, analysed table.
func TestListTenantNamesByIDs_IsAPrimaryKeyProbe(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() {
		done := context.WithoutCancel(ctx)
		_, _ = owner.Exec(done, `DELETE FROM identity.tenants WHERE slug LIKE 'tn-%'`)
		_, _ = owner.Exec(done, `ANALYZE identity.tenants`)
		_ = owner.Close(done)
	})
	_, err = owner.Exec(ctx, `INSERT INTO identity.tenants (id, slug, legal_name, display_name, status, created_at)
		SELECT gen_random_uuid(), 'tn-' || md5(g::text), 'Legal ' || md5((g * 7)::text), 'Display ' || md5((g * 13)::text),
		       'active', now() - (g || ' minutes')::interval
		FROM generate_series(1, 50000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE identity.tenants`)
	require.NoError(t, err)

	st := pgtest.ShippedStatement(t, "sql/tenants.sql", "ListTenantNamesByIDs")
	args := st.Args(nil, map[string]any{"tenant_ids": []string{ids.NewV7().String(), ids.NewV7().String()}})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
	} {
		tx, err := sharedPG.Pool().Begin(ctx)
		require.NoError(t, err)
		got, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		require.NotContains(t, got, "Seq Scan", "%s plan scans the table:\n%s", mode, got)
		require.Equal(t, []string{"tenants_pkey"}, pgtest.IndexNames(got), "%s plan reads another index:\n%s", mode, got)
	}
}
