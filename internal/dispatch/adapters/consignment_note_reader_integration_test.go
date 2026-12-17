//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn; package-level
// `task ci:test:int -timeout=15m` bounds execution.
// arch-test:raw-sql-justified — seeds 60,000 notes in one statement as the schema owner and reads the
// plans of the SHIPPED statement text (read out of the sqlc file); the repository inserts one aggregate
// at a time.

package adapters_test

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// C-3 on a real database: newest first, keyset-paged without skipping or repeating a note, narrowed by
// status and by the leads of a scope (the note's own customer_lead_id, RG2-I2), and never another
// company's.
func TestConsignmentNoteReader_ListPagesNarrowsAndStaysInTheCompany(t *testing.T) {
	pool := dispatchPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewConsignmentNoteRepository(pool, tx)
	reader := adapters.NewConsignmentNoteReader(pool, tx)
	tid, other := tenant.ID(ids.NewV7().String()), tenant.ID(ids.NewV7().String())
	base := nowUTC()
	leadA, leadB := ids.NewV7().String(), ids.NewV7().String()

	add := func(tid tenant.ID, lead string, at time.Time) *consignmentnote.ConsignmentNote {
		cn, err := consignmentnote.New(consignmentnote.NewInput{
			ID: consignmentnote.ID(ids.NewV7().String()), TenantID: tid, OrderID: consignmentnote.OrderID(ids.NewV7().String()),
			CustomerLeadID: consignmentnote.LeadID(lead),
			CarrierName:    "BlueDart", BoxCount: 1, WeightGrams: 1000, CreatedByMembershipID: membership.ID(ids.NewV7().String()), Now: at,
		})
		require.NoError(t, err)
		require.NoError(t, repo.Add(t.Context(), cn))
		return cn
	}
	n1, n2, n3 := add(tid, leadA, base), add(tid, leadB, base.Add(time.Minute)), add(tid, leadA, base.Add(2*time.Minute))
	add(other, leadA, base.Add(time.Hour))
	require.NoError(t, repo.UpdateByID(t.Context(), tid, n2.ID(), func(c *consignmentnote.ConsignmentNote) (bool, error) {
		at, attempt := base.Add(3*time.Minute), ids.NewV7().String()
		if err := c.RequestDispatch(attempt, "DOCKET-1", membership.ID(ids.NewV7().String()), at); err != nil {
			return false, err
		}
		return c.CompleteDispatch(attempt, at), nil
	}))

	idsOf := func(rows []query.ConsignmentNoteView) []string {
		out := make([]string, 0, len(rows))
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return out
	}
	all, err := reader.ListNotes(t.Context(), tid, query.NoteListFilter{}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Equal(t, []string{n3.ID().String(), n2.ID().String(), n1.ID().String()}, idsOf(all), "newest first, this company only")

	first, err := reader.ListNotes(t.Context(), tid, query.NoteListFilter{}, pagination.Cursor{}, 2)
	require.NoError(t, err)
	cur := pagination.Cursor{SortValue: first[1].CreatedAt, ID: first[1].ID}
	next, err := reader.ListNotes(t.Context(), tid, query.NoteListFilter{}, cur, 2)
	require.NoError(t, err)
	require.Equal(t, []string{n1.ID().String()}, idsOf(next), "the page after the cursor, no repeat, no skip")

	dispatched, err := reader.ListNotes(t.Context(), tid, query.NoteListFilter{Status: "dispatched"}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Equal(t, []string{n2.ID().String()}, idsOf(dispatched))

	ofA := query.NoteListFilter{Leads: query.LeadFilter{Restricted: true, IDs: []string{leadA}}}
	scoped, err := reader.ListNotes(t.Context(), tid, ofA, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Equal(t, []string{n3.ID().String(), n1.ID().String()}, idsOf(scoped), "only the notes of the scope's leads, this company only")
	scopedFirst, err := reader.ListNotes(t.Context(), tid, ofA, pagination.Cursor{}, 1)
	require.NoError(t, err)
	scopedNext, err := reader.ListNotes(t.Context(), tid, ofA, pagination.Cursor{SortValue: scopedFirst[0].CreatedAt, ID: scopedFirst[0].ID}, 1)
	require.NoError(t, err)
	require.Equal(t, []string{n1.ID().String()}, idsOf(scopedNext), "the scoped list pages on the same keyset")
	none, err := reader.ListNotes(t.Context(), tid, query.NoteListFilter{Leads: query.LeadFilter{Restricted: true, IDs: []string{}}}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, none, "a restricted filter with no lead matches nothing")
}

// Both list statements are served by their own index under a custom AND a generic plan, for every scope
// (RG2-I2): the whole company walks the company's keyset (or, with a status, its status keyset under a
// custom plan); a restricted scope reads its leads' notes through idx_cn_tenant_lead_created, except a
// custom plan for a team that holds most of the company, which walks the keyset and filters. Realistic
// statistics: one company of 40,000 notes over 5,000 leads (about 8 notes a lead, two years of orders)
// beside five companies of 4,000; a rep's own scope holds 40 leads, a team lead's 3,000.
func TestConsignmentNotesList_UsesItsOwnIndexForEveryScopeUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// The rows land in the package's shared table, whose statistics every later plan gate reads: they go
	// away with the test, and the statistics are gathered again without them.
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one note
	tail := pgtest.Tail{Seed: "nt", From: 6, To: 5005, Each: 1, Like: pgtest.Company("nt", 0)}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "dispatch.consignment_notes", Where: `tenant_id IN (SELECT md5('nt' || g)::uuid FROM generate_series(0, 5) g)`},
		tail.Rows("dispatch.consignment_notes"))
	_, err = owner.Exec(ctx, `INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, box_count, weight_grams, created_at, created_by_membership_id, packed_at)
		SELECT gen_random_uuid(), md5('nt0')::uuid, gen_random_uuid(), md5('nl' || (g % 5000))::uuid,
		       (ARRAY['pending','dispatched','in_transit','delivered','failed'])[1 + g % 5], 'BlueDart', 1, 1000,
		       now() - (g || ' minutes')::interval, gen_random_uuid(), now() - (g || ' minutes')::interval
		FROM generate_series(1, 40000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, box_count, weight_grams, created_at, created_by_membership_id, packed_at)
		SELECT gen_random_uuid(), md5('nt' || (1 + g % 5))::uuid, gen_random_uuid(), md5('no' || (g % 2500))::uuid,
		       (ARRAY['pending','dispatched','in_transit','delivered','failed'])[1 + g % 5], 'BlueDart', 1, 1000,
		       now() - (g || ' minutes')::interval, gen_random_uuid(), now() - (g || ' minutes')::interval
		FROM generate_series(1, 20000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "dispatch.consignment_notes") // and analysed
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('nt0')::uuid`).Scan(&tenantID))
	leads := func(n int) []string {
		out := make([]string, 0, n)
		for k := range n {
			var id uuid.UUID
			require.NoError(t, owner.QueryRow(ctx, `SELECT md5('nl' || $1::text)::uuid`, strconv.Itoa(k)).Scan(&id))
			out = append(out, id.String())
		}
		return out
	}
	own, team := leads(40), leads(3000)

	company := pgtest.ShippedStatement(t, "sql/consignment_notes.sql", "ListConsignmentNotesPage")
	ofLeads := pgtest.ShippedStatement(t, "sql/consignment_notes.sql", "ListConsignmentNotesPageOfLeads")
	page := func(status string, lead []string) map[string]any {
		named := map[string]any{"tenant_id": tenantID, "status": status,
			"cursor_created_at": pagination.FirstPageSortValue(), "cursor_id": uuid.Max, "row_limit": 51}
		if lead != nil {
			named["lead_ids"] = lead
		}
		return named
	}
	cases := []struct {
		name           string
		st             pgtest.Statement
		named          map[string]any
		custom, generc string // the only index each plan may read
	}{
		{"all scope", company, page("", nil), "idx_cn_tenant_created_keyset", "idx_cn_tenant_created_keyset"},
		{"all scope, by status", company, page("in_transit", nil), "idx_cn_tenant_status_created", "idx_cn_tenant_created_keyset"},
		// A restricted scope reads each of its leads' newest notes through the lead index, at most a page of
		// them, under a custom and a generic plan alike: bounded by the scope, never a walk of the company's
		// keyset filtered by lead (lane ST: a generic plan priced that walk as a few rows beside the tail).
		{"own scope", ofLeads, page("", own), "idx_cn_tenant_lead_created", "idx_cn_tenant_lead_created"},
		{"own scope, by status", ofLeads, page("in_transit", own), "idx_cn_tenant_lead_open", "idx_cn_tenant_lead_created"},
		{"team scope", ofLeads, page("", team), "idx_cn_tenant_lead_created", "idx_cn_tenant_lead_created"},
		{"team scope, by status", ofLeads, page("in_transit", team), "idx_cn_tenant_lead_open", "idx_cn_tenant_lead_created"},
	}
	for _, tc := range cases {
		args := tc.st.Args(t, nil, tc.named)
		for _, p := range []struct {
			mode, want string
			plan       func(pgx.Tx) (string, error)
		}{
			{"custom", tc.custom, func(tx pgx.Tx) (string, error) { return tc.st.Plan(ctx, tx, args...) }},
			{"generic", tc.generc, func(tx pgx.Tx) (string, error) { return tc.st.GenericPlan(ctx, tx, args...) }},
		} {
			tx, err := sharedPG.Pool().Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, ctx, tx, tenantID.String())
			got, err := p.plan(tx)
			require.NoError(t, tx.Rollback(ctx))
			require.NoError(t, err)
			// the plan text binds the 3,000 ids of a team: name the indexes, not the whole plan
			assert.Equal(t, []string{p.want}, pgtest.IndexNames(got), "%s (%s) reads another index than its own", tc.name, p.mode)
			assert.False(t, strings.Contains(got, `"Node Type": "Seq Scan"`), "%s (%s) scans the whole table", tc.name, p.mode)
			if tc.st.SQL == ofLeads.SQL {
				sorts := 1
				if p.want != "idx_cn_tenant_lead_created" {
					sorts = 2
				}
				requireReadsPerLead(t, got, p.want, sorts, tc.name+" ("+p.mode+")")
			}
		}
	}
}

// requireReadsPerLead requires a restricted read to take the notes one lead at a time: every read of the
// table an Index Scan of index fixing the company and the lead by equality. The page index
// (idx_cn_tenant_lead_created) yields each lead's notes newest first, so a page's only Sort is its own over
// the leads' rows; the open notes' indexes hold no order, so each lead's open rows are sorted too (wantSorts).
func requireReadsPerLead(t *testing.T, plan, index string, wantSorts int, what string) {
	t.Helper()
	reads, sorts := 0, 0
	pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
		if n.NodeType == "Sort" || n.NodeType == "Incremental Sort" {
			sorts++
		}
		if n.Relation != "consignment_notes" && n.IndexName == "" {
			return
		}
		reads++
		assert.Equal(t, "Index Scan", n.NodeType, "%s reads the notes by %s %s, not one lead at a time", what, n.NodeType, n.IndexName)
		assert.Equal(t, index, n.IndexName, "%s reads the notes through another index", what)
		for _, col := range []string{"tenant_id = ", "customer_lead_id = "} {
			assert.Contains(t, n.IndexCond, col, "%s reads %s without fixing %s", what, n.IndexName, col)
		}
	})
	assert.Equal(t, 1, reads, "%s reads the notes once per lead, through one scan", what)
	assert.Equal(t, wantSorts, sorts, "%s sorts what its index already orders", what)
}
