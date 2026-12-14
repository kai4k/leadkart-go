//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 60,000 leads and their assignment history in single statements as the
// schema owner and reads the plans of the SHIPPED statement text (read out of the sqlc file); the repository
// inserts one aggregate at a time and the history is written by the command layer.

package adapters_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// seedBatchBook seeds 6 companies x 10,000 leads, each lead with the history row of its one single
// assignment (no batch: most of the table), and, in company 0, a handover of 2,000 leads (a leaver's
// book) whose rows share one batch id; company 1 reuses that batch id for 100 leads, so a read that
// forgot the company would find them. A third of the other rows came in by the 200 earlier bulk moves
// of about 100 leads each, as in a company that has run for a while: with one batch id in the whole
// table, a generic plan priced any batch at every batched row, and read the company's leads first
// in about one run in eight. It returns company 0 and the batch id.
func seedBatchBook(t *testing.T, owner *pgx.Conn, seed string) (company uuid.UUID, batch uuid.UUID) {
	t.Helper()
	ctx := t.Context()
	_, err := owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, source_purchase_id, assignee_membership_id, created_at)
		SELECT md5($1::text || 'lead' || g)::uuid, md5($1::text || (g % 6))::uuid, 'new', 'warm', 'Lead ' || g, '+9196' || lpad(g::text, 8, '0'),
		       gen_random_uuid(), md5($1::text || 'assignee' || (g % 40))::uuid, now() - (g || ' minutes')::interval
		FROM generate_series(1, 60000) g`, seed)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO crm.assignment_history (id, tenant_id, lead_id, previous_assignee_membership_id, assignee_membership_id, assigned_by_membership_id, reason, assigned_at, batch_id)
		SELECT gen_random_uuid(), md5($1::text || (g % 6))::uuid, md5($1::text || 'lead' || g)::uuid, NULL, md5($1::text || 'assignee' || (g % 40))::uuid,
		       md5($1::text || 'admin')::uuid, 'assigned', now() - (g || ' minutes')::interval,
		       CASE WHEN g % 6 = 0 AND g % 30 = 0 THEN md5($1::text || 'handover')::uuid
		            WHEN g % 6 = 1 AND g % 600 = 1 THEN md5($1::text || 'handover')::uuid
		            WHEN g % 3 = 0 THEN md5($1::text || 'bulk' || (g / 300))::uuid END
		FROM generate_series(1, 60000) g`, seed)
	require.NoError(t, err)
	// the history goes back with its leads (crmSeedOwner gives the leads back), the tail's with it
	sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.assignment_history", Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 5) g)`, Args: []any{seed}},
		crmTail(seed, 6).Rows("crm.assignment_history"))
	// beside the long tail of one-lead companies (crmTail), which also gathers both tables' statistics
	pgtest.SeedTail(t, owner, crmTail(seed, 6), "crm.crm_leads", "crm.assignment_history")
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || '0')::uuid, md5($1::text || 'handover')::uuid`, seed).Scan(&company, &batch))
	return company, batch
}

// "The book X left" on a real database: the lead list narrowed by a handover id returns exactly the
// leads of that batch in that company, newest first without skipping or repeating a row across pages,
// and still honours the other filters.
func TestLeadRepository_ListByBatch(t *testing.T) {
	pool := crmRepoFixture(t)
	repo := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	owner := crmSeedOwner(t, "lb")
	company, batch := seedBatchBook(t, owner, "lb")
	tid := tenant.ID(company.String())
	tctx := withTenantCtxFromString(t.Context(), tid.String())

	var got []crmlead.ID
	cursor := pagination.Cursor{}
	for {
		page, err := repo.ListPage(tctx, tid, crmlead.ListFilter{BatchID: batch.String()}, cursor, 200)
		require.NoError(t, err)
		for _, l := range page.Items {
			require.Equal(t, tid, l.TenantID())
			got = append(got, l.ID())
		}
		if !page.HasMore {
			break
		}
		cursor, err = pagination.Decode(page.NextCursor)
		require.NoError(t, err)
	}
	// g % 6 = 0 and g % 30 = 0 -> 2,000 leads of company 0 in the batch; company 1's 100 are not read
	require.Len(t, got, 2000, "the batch's leads of this company, each once")
	seen := map[crmlead.ID]bool{}
	for _, id := range got {
		require.False(t, seen[id], "lead %s listed twice", id)
		seen[id] = true
	}

	none, err := repo.ListPage(tctx, tid, crmlead.ListFilter{BatchID: uuid.NewString()}, pagination.Cursor{}, 50)
	require.NoError(t, err)
	require.Empty(t, none.Items, "a batch that moved nothing lists nothing")

	narrowed, err := repo.ListPage(tctx, tid, crmlead.ListFilter{BatchID: batch.String(), Stage: crmlead.StageConverted}, pagination.Cursor{}, 50)
	require.NoError(t, err)
	require.Empty(t, narrowed.Items, "the other filters still apply inside the batch")
}

// The batch read starts from the batch's rows in their own index under a custom AND a generic plan:
// never a scan of the company's leads or of the whole history table, in a company of 10,000 leads
// whose history is mostly single assignments.
func TestBatchLeadsRead_UsesTheBatchIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner := crmSeedOwner(t, "bt")
	company, batch := seedBatchBook(t, owner, "bt")

	st := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "ListBatchCrmLeadsPage")
	args := st.Args(t, []any{company}, map[string]any{"batch_id": batch, "page_size": 51, "self_unassigned": false, "purchased_only": false, "manual_only": false, "imported_only": false, "missing": ""})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
	} {
		tx, err := sharedPG.Pool().Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, company.String())
		got, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		// exactly the batch's own index, then each lead by one of its two id keys (leadByIDKeys, the
		// package's rule for every read of leads by id: the planner takes either from one ANALYZE to the
		// next): no other index of either table stands in, and no sequential scan beside them
		used := pgtest.IndexNames(got)
		require.Len(t, used, 2, "%s plan:\n%s", mode, got)
		require.Contains(t, used, "idx_assignment_history_tenant_batch", "%s plan:\n%s", mode, got)
		require.True(t, slices.ContainsFunc(used, func(ix string) bool { return slices.Contains(leadByIDKeys, ix) }), "%s plan probes leads by something else:\n%s", mode, got)
		require.NotContains(t, got, "Seq Scan", "%s plan scans a whole table", mode)
	}
}
