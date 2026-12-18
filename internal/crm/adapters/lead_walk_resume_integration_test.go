//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 2,400 leads in one statement (last-contacted times with ties and a null block) as the schema owner, and reads the
// database's own order of them as the oracle.

package adapters_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// A walk that spends its scan budget inside a segment, or exactly where one segment ends and the next begins, resumes from the right row (m1): 2,400 leads, 1,440
// contacted (in groups of ten that share a time) before a block of 960 never contacted, 10 of them named "Pick" (every 240th: six contacted, four never; fewer than a page in a budget). With a
// name text under last_contacted the name is a residual: the first requests read their 1,000 entries and answer short pages; the pages put end to end are the
// database's own order of the matches, none twice, none lost, in both directions.
func TestLeadWalks_ResumeAfterABudgetInASegmentAndAtTheNullBoundary(t *testing.T) {
	pool := crmRepoFixture(t)
	ctx := t.Context()
	repo := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	tid := uuid.New()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.crm_leads", Where: "tenant_id = $1", Args: []any{tid}})
	_, err = owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at, last_contacted_at)
		SELECT gen_random_uuid(), $1, 'new', 'warm', CASE WHEN g % 240 = 0 THEN 'Pick ' || g ELSE 'Other ' || g END,
		       '+9198' || lpad(g::text, 8, '0'), now() - (g || ' minutes')::interval,
		       CASE WHEN g <= 1440 THEN date_trunc('minute', now()) - ((g / 10) || ' hours')::interval END
		FROM generate_series(1, 2400) g`, tid)
	require.NoError(t, err)
	tctx := withTenantCtxFromString(ctx, tid.String())
	for _, tc := range []struct{ sort, order string }{
		{"last_contacted:desc", "last_contacted_at DESC NULLS LAST, id DESC"},
		{"last_contacted:asc", "last_contacted_at ASC NULLS FIRST, id ASC"},
	} {
		rows, err := owner.Query(ctx, `SELECT id FROM crm.crm_leads WHERE tenant_id = $1 AND contact_name LIKE 'Pick%' ORDER BY `+tc.order, tid)
		require.NoError(t, err)
		want, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		require.NoError(t, err)
		require.Len(t, want, 10)
		key, dir, _ := strings.Cut(tc.sort, ":")
		sort := listquery.Sort{Key: key, Dir: listquery.Dir(dir)}
		var got []uuid.UUID
		var cursor pagination.Cursor
		short := 0
		for requests := 0; ; requests++ {
			require.Less(t, requests, 40, "%s: the cursor never ends", tc.sort)
			page, err := repo.ListSorted(tctx, tenant.ID(tid.String()), crmlead.ListFilter{NameQuery: "pick"}, sort, cursor, 7)
			require.NoError(t, err, tc.sort)
			if len(page.Items) < 7 && page.HasMore {
				short++
			}
			for _, it := range page.Items {
				got = append(got, uuid.MustParse(it.Lead.ID().String()))
			}
			if !page.HasMore {
				break
			}
			cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListCrmLeads, tid.String()), tc.sort, pagination.ValueTime.Nullable())
			require.NoError(t, err, tc.sort)
		}
		require.Equal(t, want, got, "%s: the pages end to end are the database's order of the matches", tc.sort)
		require.Positive(t, short, "%s: a request ended at its budget before the page filled", tc.sort)
	}
}

// A read of several walks is run by the shared rule (pagination.PathOfWalks), counted in statements: a team with no residual is ONE batch of its members' walks
// (exact pages, up to 200 walks of at most 51 rows); with a residual (a name under a sort that does not serve it) the walks share the scan budget in one batch
// while there are at most 1000 / (page + 1) of them; past either edge the company's walk runs alone with the team as a residual. Both sides of each edge.
func TestLeadWalks_SeveralWalksAreOneBatchOrTheCompanyWalk(t *testing.T) {
	counter := pgtest.NewQueryCounter()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN())
	require.NoError(t, err)
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	repo := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	tid := uuid.New()
	sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.crm_leads", Where: "tenant_id = $1", Args: []any{tid}})
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(t.Context()) })
	_, err = owner.Exec(t.Context(), `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at, assignee_membership_id)
		SELECT gen_random_uuid(), $1::uuid, 'new', 'warm', 'Lead ' || g, '+9198' || lpad(g::text, 8, '0'), now() - (g || ' minutes')::interval,
		       md5($1::text || (g % 20))::uuid
		FROM generate_series(1, 2000) g`, tid)
	require.NoError(t, err)
	members := func(n int) []string {
		out := make([]string, n)
		for i := range n {
			out[i] = uuid.NewSHA1(uuid.Nil, []byte(fmt.Sprint(i))).String()
		}
		return out
	}
	tctx := withTenantCtxFromString(t.Context(), tid.String())
	const batch, walk = "WalkCrmLeadsByCreatedDescBatch", "WalkCrmLeadsByCreatedDesc"
	for _, tc := range []struct {
		name    string
		members int
		page    int
		nameQ   string
		batched int
		walks   int
	}{
		{"no residual, 200 x 51: one batch of 200 walks", 200, 50, "", 200, 0},
		{"no residual, 201 members: the company's walk", 201, 50, "", 0, 1},
		{"no residual, 50 x 201: one batch of 50 walks", 50, 200, "", 50, 0},
		{"no residual, 51 x 201: the company's walk", 51, 200, "", 0, 1},
		{"a name, 19 members at a page of 50: one batch of 19", 19, 50, "lead", 19, 0},
		{"a name, 20 members at a page of 50: the company's walk", 20, 50, "lead", 0, 1},
		{"a name, 4 members at a page of 200: one batch of 4", 4, 200, "lead", 4, 0},
		{"a name, 5 members at a page of 200: the company's walk", 5, 200, "lead", 0, 1},
	} {
		counter.Reset()
		f := crmlead.ListFilter{NameQuery: tc.nameQ, Owner: crmlead.OwnerFilter{Restricted: true, Members: members(tc.members)}}
		_, err := repo.ListSorted(tctx, tenant.ID(tid.String()), f, listquery.Sort{Key: "created", Dir: listquery.Desc}, pagination.Cursor{}, tc.page)
		require.NoError(t, err, tc.name)
		counts := counter.Counts()
		require.Equal(t, tc.batched, counts[batch], "%s: batched walks", tc.name)
		require.Equal(t, tc.walks, counts[walk], "%s: company walks", tc.name)
		wantBatches := 0
		if tc.batched > 0 {
			wantBatches = 1
		}
		require.Equal(t, wantBatches, counter.Batches(), "%s: batches sent", tc.name)
	}
}

// A null segment that ends exactly on the budget (review I1): 1,000 and 2,000 never-contacted leads in front of 100 contacted ones, a name only ten of the contacted ones hold,
// last_contacted:asc (the null segment first). Every request answers a short page, has_more true, and a cursor that opens; the pages end at the
// end of the list, and the ten are found.
func TestLeadWalks_ANullSegmentEndingExactlyOnTheBudgetIssuesACursorThatOpens(t *testing.T) {
	pool := crmRepoFixture(t)
	ctx := t.Context()
	repo := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	for _, nulls := range []int{1000, 2000} {
		tid := uuid.New()
		sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.crm_leads", Where: "tenant_id = $1", Args: []any{tid}})
		_, err = owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at, last_contacted_at)
			SELECT gen_random_uuid(), $1, 'new', 'warm', CASE WHEN g > $2 AND g % 10 = 0 THEN 'Pick ' || g ELSE 'Other ' || g END, '+9198' || lpad(g::text, 8, '0'), now() - (g || ' minutes')::interval,
			       CASE WHEN g > $2 THEN now() - (g || ' hours')::interval END
			FROM generate_series(1, $2 + 100) g`, tid, nulls)
		require.NoError(t, err)
		tctx := withTenantCtxFromString(ctx, tid.String())
		sort := listquery.Sort{Key: "last_contacted", Dir: listquery.Asc}
		var cursor pagination.Cursor
		found := 0
		for requests := 0; ; requests++ {
			require.Less(t, requests, 10, "%d nulls: the cursor never ends", nulls)
			page, err := repo.ListSorted(tctx, tenant.ID(tid.String()), crmlead.ListFilter{NameQuery: "pick"}, sort, cursor, 50)
			require.NoError(t, err, "%d nulls", nulls)
			found += len(page.Items)
			if !page.HasMore {
				break
			}
			cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListCrmLeads, tid.String()), sort.String(), pagination.ValueTime.Nullable())
			require.NoError(t, err, "%d nulls: request %d issued a cursor the next request refuses", nulls, requests)
		}
		require.Equal(t, 10, found, "%d nulls: the contacted leads that match, after the null segment", nulls)
	}
}
