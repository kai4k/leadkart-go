//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 40,000 notes in one statement as the schema owner and reads the plan of the
// SHIPPED statement text (read out of the sqlc file); the repository adds one aggregate at a time.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// A lead's notes on a real database: written once, newest first, keyset-paged without skipping or repeating a
// row, never another lead's or company's; each written note raises one crm.lead_note_added.v1 and a workbook row
// replayed (the same import and source key) is no second note and no second event.
func TestLeadNoteRepository_AddsPagesAndKeepsAReplayedImportRowOnce(t *testing.T) {
	pool := crmRepoFixture(t)
	ctx := t.Context()
	tx := pg.NewTransactor(pool)
	leads := adapters.NewCrmLeadRepository(pool, tx)
	notes := adapters.NewLeadNoteRepository(pool, tx)
	tid := tenant.ID(ids.NewV7().String())
	tctx := withTenantCtxFromString(ctx, tid.String())
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	author := uuid.NewString()

	newLead := func() crmlead.ID {
		l, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(ids.NewV7().String()), tid, newSnapshot(t, ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()), now)
		require.NoError(t, err)
		require.NoError(t, leads.Add(tctx, l))
		return l.ID()
	}
	lead, other := newLead(), newLead()
	mk := func(lead crmlead.ID, body string, at time.Time) leadnote.ID {
		n, err := leadnote.New(leadnote.ID(ids.NewV7().String()), tid, lead, body, author, at)
		require.NoError(t, err)
		added, err := notes.Add(tctx, n)
		require.NoError(t, err)
		require.True(t, added)
		return n.ID()
	}
	first, second, third := mk(lead, "first", now), mk(lead, "second", now.Add(time.Hour)), mk(lead, "third", now.Add(2*time.Hour))
	mk(other, "elsewhere", now.Add(3*time.Hour))

	p1, err := notes.ListPageByLead(tctx, tid, lead, pagination.Cursor{}, 2)
	require.NoError(t, err)
	require.Len(t, p1.Items, 2)
	require.Equal(t, []leadnote.ID{third, second}, []leadnote.ID{p1.Items[0].ID(), p1.Items[1].ID()}, "newest first")
	require.True(t, p1.HasMore)
	cur, err := pagination.Decode(p1.NextCursor, pagination.BindTenant(pagination.ListCrmLeadNotes, tid))
	require.NoError(t, err)
	p2, err := notes.ListPageByLead(tctx, tid, lead, cur, 2)
	require.NoError(t, err)
	require.Len(t, p2.Items, 1)
	require.Equal(t, first, p2.Items[0].ID())
	require.False(t, p2.HasMore)
	require.Equal(t, author, p2.Items[0].CreatedByMembershipID())

	// an imported row: the same import and key is the same note, with no second event
	imp := uuid.NewString()
	imported := func(body string) (bool, *leadnote.LeadNote) {
		n, err := leadnote.NewImported(leadnote.ID(ids.NewV7().String()), tid, lead, body, author, "Asha Rao", imp, "L-17", now.Add(4*time.Hour))
		require.NoError(t, err)
		added, err := notes.Add(tctx, n)
		require.NoError(t, err)
		return added, n
	}
	added, _ := imported("from the workbook")
	require.True(t, added)
	added, _ = imported("from the workbook, again")
	require.False(t, added, "the same import and source key is the same note")
	all, err := notes.ListPageByLead(tctx, tid, lead, pagination.Cursor{}, 50)
	require.NoError(t, err)
	require.Len(t, all.Items, 4, "three typed notes and one imported: the replayed row added none")
	got := all.Items[0]
	require.Equal(t, "from the workbook", got.Body())
	require.Equal(t, imp, got.ImportID())
	require.Equal(t, "L-17", got.SourceKey())
	require.Equal(t, "Asha Rao", got.ByName())

	var events int
	for _, row := range messagingtest.DrainOutbox(ctx, t, pool) {
		if row.Message.Metadata.Get(messaging.HeaderTenantID) == tid.String() && row.Message.Metadata.Get("event_type") == "crm.lead_note_added.v1" {
			events++
		}
	}
	require.Equal(t, 5, events, "one event per note written: four typed or imported plus the other lead's; the replayed row raised none")
}

// The notes read walks (tenant, lead, created_at, id) for a page and never sorts or scans a company's notes: the
// shipped statement, planned custom and generic as the application role under RLS, on 20 companies of 2,000 leads.
func TestLeadNoteReads_UseTheTenantLeadIndexUnderRLS(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })

	seeded := `tenant_id IN (SELECT md5('nt' || g)::uuid FROM generate_series(0, 19) g)`
	tail := crmTail("nt", 20)
	sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.lead_notes", Where: seeded}, tail.Rows("crm.lead_notes"))
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO crm.lead_notes (id, tenant_id, lead_id, body, created_by_membership_id, created_at)
		SELECT gen_random_uuid(), md5('nt' || (g % 20))::uuid, md5('nl' || (g % 2000))::uuid, 'a note',
		       md5('nm' || (g % 7))::uuid, now() - (g || ' minutes')::interval
		FROM generate_series(1, 40000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "crm.lead_notes")

	var tenantID, leadID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('nt0')::uuid, md5('nl20')::uuid`).Scan(&tenantID, &leadID))
	named := func(over map[string]any) map[string]any {
		m := map[string]any{"page_size": 51}
		for k, v := range over {
			m[k] = v
		}
		return m
	}
	row := func(name string, over map[string]any) pgtest.SortGateRow {
		return pgtest.SortGateRow{
			Name:        name,
			Statement:   pgtest.ShippedStatement(t, "sql/lead_notes.sql", "ListLeadNotesPageByLead"),
			Positional:  []any{tenantID, leadID},
			Named:       named(over),
			Tenant:      tenantID.String(),
			Modes:       []pgtest.PlanMode{pgtest.Custom, pgtest.Generic},
			WantIndexes: []string{"idx_lead_notes_tenant_lead_created"},
		}
	}
	pgtest.SortGate(t, sharedPG.Pool(), []pgtest.SortGateRow{
		row("first page", nil),
		row("after a cursor", map[string]any{"cursor_created_at": time.Now().Add(-time.Hour), "cursor_id": uuid.New()}),
	})
}
