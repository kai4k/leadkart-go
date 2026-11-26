//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 60,000 leads in one statement as the schema owner and reads the plans of
// the SHIPPED statement text (read out of the sqlc file); the repository inserts one aggregate at a time.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LB-1 and LB-2 on a real database: the pool lists only unassigned leads, the source filter splits
// purchased from hand-entered ones, and both page by keyset without skipping or repeating a row.
func TestLeadRepository_ListPoolAndSource(t *testing.T) {
	pool := crmRepoFixture(t)
	ctx := t.Context()
	repo := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	tid := tenant.ID(ids.NewV7().String())
	tctx := withTenantCtxFromString(ctx, tid.String())
	base := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	actor := uuid.NewString()

	// five leads, oldest first: p1 purchased+assigned, m1 manual, p2 purchased, m2 manual, p3 purchased
	phones := []string{"", "+919876500001", "+919876500002", "+919876500003", "+919876500004", "+919876500005"}
	mk := func(i int, purchased bool) *crmlead.CrmLead {
		at := base.Add(time.Duration(i) * time.Minute)
		var l *crmlead.CrmLead
		var err error
		if purchased {
			l, err = crmlead.NewFromPurchaseSnapshot(crmlead.ID(ids.NewV7().String()), tid, newSnapshot(t, ids.NewV7().String(), ids.NewV7().String(), actor), at)
		} else {
			l, err = crmlead.New(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: "Hand Entered", PhoneE164: phones[i], Pincode: "452001"}, actor, at)
		}
		require.NoError(t, err)
		require.NoError(t, repo.Add(tctx, l))
		return l
	}
	p1, m1, p2, m2, p3 := mk(1, true), mk(2, false), mk(3, true), mk(4, false), mk(5, true)
	require.NoError(t, repo.UpdateByID(tctx, tid, p1.ID(), func(l *crmlead.CrmLead) (bool, error) {
		return true, l.Assign(actor, actor, "", base)
	}))

	list := func(f crmlead.ListFilter, c pagination.Cursor, size int) pagination.Page[*crmlead.CrmLead] {
		page, err := repo.ListPage(tctx, tid, f, c, size)
		require.NoError(t, err)
		return page
	}
	idsOf := func(p pagination.Page[*crmlead.CrmLead]) []crmlead.ID {
		out := make([]crmlead.ID, 0, len(p.Items))
		for _, l := range p.Items {
			out = append(out, l.ID())
		}
		return out
	}

	pool1 := list(crmlead.ListFilter{UnassignedOnly: true}, pagination.Cursor{}, 3)
	require.Equal(t, []crmlead.ID{p3.ID(), m2.ID(), p2.ID()}, idsOf(pool1), "the pool, newest first, without the assigned lead")
	require.True(t, pool1.HasMore)
	cursor, err := pagination.Decode(pool1.NextCursor)
	require.NoError(t, err)
	pool2 := list(crmlead.ListFilter{UnassignedOnly: true}, cursor, 3)
	require.Equal(t, []crmlead.ID{m1.ID()}, idsOf(pool2))
	require.False(t, pool2.HasMore)

	require.Equal(t, []crmlead.ID{m2.ID(), m1.ID()}, idsOf(list(crmlead.ListFilter{Source: crmlead.SourceManual}, pagination.Cursor{}, 10)))
	require.Equal(t, []crmlead.ID{p3.ID(), p2.ID(), p1.ID()}, idsOf(list(crmlead.ListFilter{Source: crmlead.SourcePurchased}, pagination.Cursor{}, 10)))
	require.Equal(t, []crmlead.ID{m2.ID(), m1.ID()}, idsOf(list(crmlead.ListFilter{UnassignedOnly: true, Source: crmlead.SourceManual}, pagination.Cursor{}, 10)))
}

// The pool's keyset read is served by its partial index under a custom AND a generic plan, never a scan
// of the table: the pool is a small slice of a large company, and the statement carries the predicate
// as a literal so the generic plan can prove the index applies.
func TestUnassignedLeadsRead_UsesItsPartialIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// 6 companies x 10,000 leads; 1 in 5 has no assignee (the pool: a few thousand leads, more than a
	// page is worth sorting)
	_, err = owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, assignee_membership_id, created_at)
		SELECT gen_random_uuid(), md5('pt' || (g % 6))::uuid, 'new', 'warm', 'Pool Lead ' || g, '+9198' || lpad(g::text, 8, '0'),
		       CASE WHEN g % 5 = 0 THEN NULL ELSE md5('pa' || (g % 40))::uuid END,
		       now() - (g || ' minutes')::interval
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE crm.crm_leads`)
	require.NoError(t, err)
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('pt0')::uuid`).Scan(&tenantID))

	st := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "ListUnassignedCrmLeadsPage")
	args := st.Args([]any{tenantID}, map[string]any{"page_size": 51})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
	} {
		tx, err := sharedPG.Pool().Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenantID.String())
		got, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		if mode == "custom" {
			// the plan pgx runs (a prepared statement stays on custom plans while they are the cheaper
			// ones, and this one is): the ordered walk of the pool's own partial index, no sort step
			require.Contains(t, got, "idx_crm_leads_tenant_unassigned_created", "custom plan does not use the pool index:\n%s", got)
			require.NotContains(t, got, `"Node Type": "Sort"`, "custom plan sorts the pool:\n%s", got)
		}
		// both modes: one company's pool at most (the (tenant, assignee IS NULL) condition is an index
		// condition), never a scan of every company's leads. A generic plan cannot fold the optional
		// filters away, so it may sort the pool; that is bounded by the pool, not the table.
		require.NotContains(t, got, "Seq Scan", "%s plan scans the whole table:\n%s", mode, got)
	}
}
