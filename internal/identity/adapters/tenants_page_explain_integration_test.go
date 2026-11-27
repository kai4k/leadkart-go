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
	"context"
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
	// The rows land in the package's shared table, whose statistics every later gate reads: they go away
	// with the test and the statistics are gathered again without them (RG2-M9).
	t.Cleanup(func() {
		done := context.WithoutCancel(ctx)
		_, _ = owner.Exec(done, `DELETE FROM identity.tenants WHERE slug LIKE 'tn-%'`)
		_, _ = owner.Exec(done, `ANALYZE identity.tenants`)
		_ = owner.Close(done)
	})
	// most companies active; one in 200 suspended (the operator's "suspended" view), one in 50 pending
	_, err = owner.Exec(ctx, `INSERT INTO identity.tenants (id, slug, legal_name, display_name, status, created_at)
		SELECT gen_random_uuid(), 'tn-' || md5(g::text), 'Legal ' || md5((g * 7)::text), 'Display ' || md5((g * 13)::text),
		       CASE WHEN g % 200 = 0 THEN 'suspended' WHEN g % 50 = 0 THEN 'pending' ELSE 'active' END,
		       now() - (g || ' minutes')::interval
		FROM generate_series(1, 50000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE identity.tenants`)
	require.NoError(t, err)

	st := pgtest.ShippedStatement(t, "sql/tenants.sql", "ListTenantsPage")
	for name, tc := range map[string]struct {
		status, pattern string
		custom          string // the only index the custom plan may read
	}{
		"unfiltered": {"", "", "idx_tenants_created_keyset"},
		// a rare status: its own (status, created_at, id) index (RG2-M10: migration 20261126100038's
		// index must serve something; a prefix match accepted any tenants index)
		"by status": {"suspended", "", "idx_tenants_status_created_keyset"},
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
			want := tc.custom
			if mode == "generic" {
				// the optional filters are catch-all terms a generic plan cannot fold away: it walks the
				// keyset index and filters, a page of the newest companies at a time
				want = "idx_tenants_created_keyset"
			}
			require.Equal(t, []string{want}, pgtest.IndexNames(got), "%s %s plan reads another index than %s:\n%s", name, mode, want, got)
		}
	}
}
