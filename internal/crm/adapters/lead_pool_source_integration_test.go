//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 60,000 leads in one statement as the schema owner and reads the plans of
// the SHIPPED statement text (read out of the sqlc file); the repository inserts one aggregate at a time.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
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

	pool1 := list(crmlead.ListFilter{Owner: crmlead.OwnerFilter{Restricted: true, Pool: true}}, pagination.Cursor{}, 3)
	require.Equal(t, []crmlead.ID{p3.ID(), m2.ID(), p2.ID()}, idsOf(pool1), "the pool, newest first, without the assigned lead")
	require.True(t, pool1.HasMore)
	cursor, err := pagination.Decode(pool1.NextCursor, pagination.BindTenant(pagination.ListCrmLeadsBulk, tid))
	require.NoError(t, err)
	pool2 := list(crmlead.ListFilter{Owner: crmlead.OwnerFilter{Restricted: true, Pool: true}}, cursor, 3)
	require.Equal(t, []crmlead.ID{m1.ID()}, idsOf(pool2))
	require.False(t, pool2.HasMore)

	require.Equal(t, []crmlead.ID{m2.ID(), m1.ID()}, idsOf(list(crmlead.ListFilter{Sources: []crmlead.Source{crmlead.SourceManual}}, pagination.Cursor{}, 10)))
	require.Equal(t, []crmlead.ID{p3.ID(), p2.ID(), p1.ID()}, idsOf(list(crmlead.ListFilter{Sources: []crmlead.Source{crmlead.SourcePurchased}}, pagination.Cursor{}, 10)))
	require.Equal(t, []crmlead.ID{m2.ID(), m1.ID()}, idsOf(list(crmlead.ListFilter{Owner: crmlead.OwnerFilter{Restricted: true, Pool: true}, Sources: []crmlead.Source{crmlead.SourceManual}}, pagination.Cursor{}, 10)))
}

// The pool's walk of the created sort is served by its partial index, in order, never a scan of the table: the pool is a small slice of a large
// company, and the walk selector's predicate folds to the index's own (assignee IS NULL) under the custom plans the reader runs. The row the pool's
// plan gate had, converted to the walk (LF-SB-3): the read is its page, and the keyset is in the index's condition.
func TestUnassignedLeadsRead_WalksItsPartialIndex(t *testing.T) {
	ctx := t.Context()
	owner := crmSeedOwner(t, "pt")
	// 6 companies x 10,000 leads; 1 in 5 has no assignee (the pool: a few thousand leads, more than a page is worth sorting)
	_, err := owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, assignee_membership_id, created_at)
		SELECT gen_random_uuid(), md5('pt' || (g % 6))::uuid, 'new', 'warm', 'Pool Lead ' || g, '+9198' || lpad(g::text, 8, '0'),
		       CASE WHEN g % 5 = 0 THEN NULL ELSE md5('pa' || (g % 40))::uuid END,
		       now() - (g || ' minutes')::interval
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, crmTail("pt", 6), "crm.crm_leads")
	_, err = owner.Exec(ctx, `ANALYZE crm.crm_leads`)
	require.NoError(t, err)
	pgtest.Seeded(t, owner, "crm.crm_leads")
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('pt0')::uuid`).Scan(&tenantID))
	pgtest.SortGate(t, sharedPG.Pool(), []pgtest.SortGateRow{leadWalkRow(t, "the pool", leadWalkGates[0], tenantID, "idx_crm_leads_tenant_unassigned_created",
		map[string]any{"walk": "pool", "owner_restricted": true, "owner_pool": true}, 0)})
}

// crmSeedOwner opens the owner connection a plan gate seeds leads through; the rows of tables
// (crm.crm_leads when none is named) of the six md5(seed || 0..5) companies and of their tail
// (crmTail(seed, 6)) are deleted in the gate's one give-back when the test ends and the tables
// re-analysed, so later gates plan against their own statistics (RG2-M9).
func crmSeedOwner(t *testing.T, seed string, tables ...string) *pgx.Conn {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	if len(tables) == 0 {
		tables = []string{"crm.crm_leads"}
	}
	back := make([]pgtest.Rows, 0, 2*len(tables))
	for _, table := range tables {
		back = append(back, pgtest.Rows{Table: table, Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 5) g)`, Args: []any{seed}},
			crmTail(seed, 6).Rows(table))
	}
	sharedPG.GiveBack(t, back...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	return owner
}

// RG2-M14: ?source=manual in a company of 10,000 purchased leads and 30 typed in by hand reads the 30, through the manual slice's own partial index (the
// walk of the created sort whose selector names it; the import filter, which that index also holds, is the residual), never the purchased leads. The row
// the manual plan gate had, converted to the walk (LF-SB-3): a company that types every lead in reads its page, one that buys its leads reads its 30.
func TestManualLeadsRead_WalksItsPartialIndex(t *testing.T) {
	ctx := t.Context()
	owner := crmSeedOwner(t, "ms")
	_, err := owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, source_purchase_id, assignee_membership_id, created_at)
		SELECT gen_random_uuid(), md5('ms' || (g % 6))::uuid, 'new', 'warm', 'Lead ' || g, '+9197' || lpad(g::text, 8, '0'),
		       CASE WHEN g % 6 = 5 OR g % 334 = 0 THEN NULL ELSE gen_random_uuid() END,
		       md5('ma' || (g % 40))::uuid, now() - (g || ' minutes')::interval
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, crmTail("ms", 6), "crm.crm_leads")
	_, err = owner.Exec(ctx, `ANALYZE crm.crm_leads`)
	require.NoError(t, err)
	pgtest.Seeded(t, owner, "crm.crm_leads")
	var rows []pgtest.SortGateRow
	for _, company := range []string{"ms0", "ms5"} { // a company that buys its leads, 30 of 10,000 typed in; one that types every lead in
		var tenantID uuid.UUID
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text)::uuid`, company).Scan(&tenantID))
		rows = append(rows, leadWalkRow(t, "manual "+company, leadWalkGates[0], tenantID, "idx_crm_leads_tenant_manual_created",
			map[string]any{"walk": "manual", "has_residual": true, "source_set": true, "want_manual": true}, 0))
	}
	pgtest.SortGate(t, sharedPG.Pool(), rows)
}

// crmTail is the long tail of small companies every crm plan gate plans beside (lane CR): 5,000
// companies md5(seed || k), k in [from, from + 4,999], each holding one row of every table the gate
// reads, copied from its company md5(seed || 0). A SaaS table holds such a tail, and the planner prices
// "tenant_id = <a parameter or an outer column>" at 1 / n_distinct(tenant_id) of the table: beside a
// few big companies alone a company-led read looks as dear as it is, beside the tail it looks as cheap
// as a key (HomeReminderRows walked the company's leads once per reminder).
func crmTail(seed string, from int) pgtest.Tail {
	return pgtest.Tail{Seed: seed, From: from, To: from + 4999, Each: 1, Like: pgtest.Company(seed, 0)}
}
