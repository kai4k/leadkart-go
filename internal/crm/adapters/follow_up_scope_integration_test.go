//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-reason — seeds 60,000 reminders as the schema owner (seedReminderCompanies) and counts what the SHIPPED statements read.
package adapters_test

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// seedScopedReminders is a company of pending reminders over 20 assignees (500 each in company 0): the seed the follow-ups path and budget tests read.
func seedScopedReminders(t *testing.T, prefix string) uuid.UUID {
	t.Helper()
	seedReminderCompanies(t, prefix, `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at)
		SELECT gen_random_uuid(), md5($1::text ||'t' || (g % 6))::uuid, md5($1::text ||'l' || (g % 3000))::uuid, md5($1::text ||'a' || ((g / 6) % 20))::uuid,
		       'manual', 'pending', now() + (g || ' minutes')::interval, now()
		FROM generate_series(1, 60000) g`)
	var tenantID uuid.UUID
	require.NoError(t, sharedPG.Pool(t).QueryRow(t.Context(), `SELECT md5($1::text || 't0')::uuid`, prefix).Scan(&tenantID))
	return tenantID
}

func ownerIDs(t *testing.T, prefix string, n int) []string {
	t.Helper()
	out := make([]string, n)
	for i := range n {
		var id uuid.UUID
		require.NoError(t, sharedPG.Pool(t).QueryRow(t.Context(), `SELECT md5($1::text)::uuid`, fmt.Sprint(prefix, "a", i)).Scan(&id))
		out[i] = id.String()
	}
	return out
}

// Follow-ups review I2 (rulings R29, R30): a read of several walks is run by one of three paths, picked by k, the walks it makes, and p, the rows asked for (a
// page and its look-ahead row), mirroring the receipts' scope:
//   - no residual, k x p <= 10,200 (200 x 51): each walk stops at its page, all in ONE batch (one round trip): an exact page;
//   - a residual, k <= 1000 / (p + 1) (19 at p = 51, 4 at p = 201): the walks in ONE batch, an equal share of the scan budget each;
//   - anything else: the company's walk with the owners (and the filter) as residuals.
//
// Both sides of every boundary.
func TestFollowUps_SeveralWalksAreOneBatchOrTheCompanyWalk(t *testing.T) {
	t.Parallel()
	tenantID := seedScopedReminders(t, "fp")
	counter := pgtest.NewQueryCounter()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	require.NoError(t, err)
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	repo := adapters.NewReminderRepository(pool, pg.NewTransactor(pool))
	sort := listquery.Sort{Key: "due", Dir: listquery.Asc}
	const batch, walk = "WalkFollowUpsByDueAscBatch", "WalkFollowUpsByDueAsc"
	for _, tc := range []struct {
		name         string
		owners, page int
		types        []string
		batched      int // the statements of the batch (0 = none sent)
		walks        int // the company's walk
	}{
		{"no residual, 200 x 51 = 10,200: one batch of 200 walks", pagination.WalkMaxArms, 50, nil, pagination.WalkMaxArms, 0},
		{"no residual, 201 owners: the company's walk", pagination.WalkMaxArms + 1, 50, nil, 0, 1},
		{"no residual, 50 x 201 = 10,050: one batch of 50 walks", 50, 200, nil, 50, 0},
		{"no residual, 51 x 201 = 10,251: the company's walk", 51, 200, nil, 0, 1},
		{"a type, 19 owners at a page of 50: one batch of 19 walks", 19, 50, []string{"manual"}, 19, 0},
		{"a type, 20 owners at a page of 50: the company's walk", 20, 50, []string{"manual"}, 0, 1},
		{"a type, 4 owners at a page of 200: one batch of 4 walks", 4, 200, []string{"manual"}, 4, 0},
		{"a type, 5 owners at a page of 200: the company's walk", 5, 200, []string{"manual"}, 0, 1},
	} {
		counter.Reset()
		f := reminder.FollowUpFilter{Owners: ownerIDs(t, "fp", tc.owners), Types: tc.types}
		started := time.Now()
		page, err := repo.ListFollowUps(withTenantCtxFromString(t.Context(), tenantID.String()), tenant.ID(tenantID.String()), f, sort, pagination.Cursor{}, tc.page)
		require.NoError(t, err, tc.name)
		t.Logf("%s: %s", tc.name, time.Since(started).Round(time.Millisecond))
		counts := counter.Counts()
		require.Equal(t, tc.batched, counts[batch], "%s: batched walks", tc.name)
		require.Equal(t, tc.walks, counts[walk], "%s: company walks", tc.name)
		wantBatches := 0
		if tc.batched > 0 {
			wantBatches = 1
		}
		require.Equal(t, wantBatches, counter.Batches(), "%s: batches sent", tc.name)
		if tc.owners <= 20 {
			require.Len(t, page.Items, min(tc.page, 20*50), "%s: a full page", tc.name)
		}
	}
}

// Follow-ups review I1: ONE request never reads more than the scan budget and one look-ahead step, however many walks it makes. 20 named owners at a page of
// 200 with a type nothing has (every walk spends its whole share) read 20 x 202 = 4,040 index entries when each walk was its own share of at least a page.
func TestFollowUps_OneRequestWithAResidualReadsAtMostTheScanBudget(t *testing.T) {
	t.Parallel()
	tenantID := seedScopedReminders(t, "fb")
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	require.NoError(t, err)
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	repo := adapters.NewReminderRepository(pool, pg.NewTransactor(pool))
	for _, tc := range []struct {
		name         string
		owners, page int
	}{
		{"20 owners, a page of 200", 20, 200},
		{"19 owners, a page of 50", 19, 50},
		{"4 owners, a page of 200", 4, 200},
		{"3 owners, a page of 200", 3, 200},
	} {
		for _, dir := range []listquery.Dir{listquery.Asc, listquery.Desc} {
			f := reminder.FollowUpFilter{Owners: ownerIDs(t, "fb", tc.owners), Types: []string{"a type nothing has"}}
			// The table's counters are cluster-wide and other backends flush theirs late, which can only ADD to a delta: the request's own reads are the same every
			// time, so the least of five measurements is the request's (review N2), and the bound stays what it was.
			reads := int64(math.MaxInt64)
			for range 5 {
				var page pagination.Page[*reminder.Reminder]
				got := pgtest.RequestReads(t, pool, "crm.reminders", func() {
					var err error
					page, err = repo.ListFollowUps(withTenantCtxFromString(t.Context(), tenantID.String()), tenant.ID(tenantID.String()), f, listquery.Sort{Key: "due", Dir: dir}, pagination.Cursor{}, tc.page)
					require.NoError(t, err, tc.name)
				})
				require.Empty(t, page.Items, "%s: nothing matches", tc.name)
				require.True(t, page.HasMore, "%s: the budget was spent before the end: a short page that says there is more", tc.name)
				reads = min(reads, got)
			}
			require.LessOrEqual(t, reads, int64(pagination.ScanBudget+1), "%s (%s): the request read %d entries; the budget is %d and one look-ahead step", tc.name, dir, reads, pagination.ScanBudget)
			require.Greater(t, reads, int64(pagination.ScanBudget/2), "%s (%s): the walks spent their shares (%d entries)", tc.name, dir, reads)
		}
	}
}

// The other side (review M2): walks that judge no residual are the exact path, each stopping at its page and its look-ahead row, so the steps all the walks of
// one request take (the rows the walk statements return, one per index entry read, counted by the tracer: exact, and no other backend's reads in it) are at most
// owners x (page + 1), past the budget by design (an exact page is not cut short), and the page is full.
func TestFollowUps_OneRequestWithNoResidualReadsEachWalksPageAndNoMore(t *testing.T) {
	t.Parallel()
	tenantID := seedScopedReminders(t, "fe")
	counter := pgtest.NewQueryCounter()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	require.NoError(t, err)
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	repo := adapters.NewReminderRepository(pool, pg.NewTransactor(pool))
	for _, tc := range []struct {
		name         string
		owners, page int
	}{
		{"20 owners, a page of 50", 20, 50},
		{"20 owners, a page of 200", 20, 200},
		{"50 owners, a page of 200", 50, 200},
	} {
		counter.Reset()
		page, err := repo.ListFollowUps(withTenantCtxFromString(t.Context(), tenantID.String()), tenant.ID(tenantID.String()), reminder.FollowUpFilter{Owners: ownerIDs(t, "fe", tc.owners)},
			listquery.Sort{Key: "due", Dir: listquery.Asc}, pagination.Cursor{}, tc.page)
		require.NoError(t, err, tc.name)
		require.Len(t, page.Items, tc.page, "%s: a full page", tc.name)
		var steps int64
		for name, n := range counter.Rows() {
			if strings.HasPrefix(name, "WalkFollowUpsByDue") {
				steps += n
			}
		}
		require.LessOrEqual(t, steps, int64(tc.owners*(tc.page+1)), "%s: each walk stopped at its page and its look-ahead row (%d steps)", tc.name, steps)
		// the path is pinned (review N1): one batch of one walk per owner, no company walk, and every owner that holds reminders (20 do, 500 each: more than a page
		// and its look-ahead row) read exactly its page and one row more, so the request took the exact batch and not the company's walk
		require.Equal(t, 1, counter.Batches(), "%s: one round trip of walks", tc.name)
		require.Equal(t, tc.owners, counter.Counts()["WalkFollowUpsByDueAscBatch"], "%s: one walk per owner", tc.name)
		require.Zero(t, counter.Counts()["WalkFollowUpsByDueAsc"], "%s: the company's walk did not run", tc.name)
		require.GreaterOrEqual(t, steps, int64(min(tc.owners, 20)*(tc.page+1)), "%s: every owner that holds reminders read its page and its look-ahead row (%d steps)", tc.name, steps)
	}
}
