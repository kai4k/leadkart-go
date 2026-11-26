//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:serial — seeds rows shared by every subtest.
// arch-test:raw-sql-justified — seeds 50,000 companies in one statement as the schema owner and reads the
// plans of the SHIPPED statement text (read out of the sqlc file); the repositories insert one aggregate
// at a time.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// C3-3: the operator's companies list is served by indexes under a custom and a generic plan: the keyset
// walk by its (created_at, id) index, the status filter by (status, created_at, id), and the name search
// by the trigram index (the table is not behind row-level security, so a trigram predicate may be an index
// condition there).
func TestTenantsPageRead_UsesItsIndexesUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	_, err = owner.Exec(ctx, `INSERT INTO identity.tenants (id, slug, legal_name, display_name, status, created_at)
		SELECT gen_random_uuid(), 'tn-' || md5(g::text), 'Legal ' || md5((g * 7)::text), 'Display ' || md5((g * 13)::text),
		       (ARRAY['active','active','active','suspended','pending'])[1 + g % 5], now() - (g || ' minutes')::interval
		FROM generate_series(1, 50000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE identity.tenants`)
	require.NoError(t, err)

	st := pgtest.ShippedStatement(t, "sql/tenants.sql", "ListTenantsPage")
	for name, tc := range map[string]struct {
		status, pattern string
		index           string // required under the custom plan
	}{
		"unfiltered": {"", "", "idx_tenants_created_keyset"},
		// a status held by one company in five: the planner may walk the (created_at, id) index and
		// filter (about five rows per match), or use the status index; either is a short walk
		"by status": {"suspended", "", "idx_tenants_"},
		"by name":   {"", "%a3f9c1%", "idx_tenants_search_trgm"},
	} {
		args := st.Args(nil, map[string]any{
			"exclude_slug": "platform", "status": tc.status, "pattern": tc.pattern,
			"before_created_at": pagination.FirstPageSortValue().Add(0 * time.Second), "before_id": uuid.Max, "row_limit": 51,
		})
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
			"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
		} {
			tx, err := sharedPG.Pool().Begin(ctx)
			require.NoError(t, err)
			got, err := plan(tx)
			require.NoError(t, tx.Rollback(ctx))
			require.NoError(t, err)
			require.NotContains(t, got, "Seq Scan", "%s %s plan scans the whole table:\n%s", name, mode, got)
			if mode == "custom" {
				require.Contains(t, got, tc.index, "%s custom plan does not use %s:\n%s", name, tc.index, got)
			}
		}
	}
}
