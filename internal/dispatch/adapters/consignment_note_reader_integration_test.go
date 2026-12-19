//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn; package-level
// `task ci:test:int -timeout=15m` bounds execution.
// arch-test:raw-sql-justified — seeds 60,000 notes in one statement as the schema owner and reads the
// plans of the SHIPPED statement text (read out of the sqlc file); the repository inserts one aggregate
// at a time.

package adapters_test

import (
	"context"
	"maps"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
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

	list := func(f query.NoteListFilter, cursor pagination.Cursor, limit int) []query.ConsignmentNoteView {
		t.Helper()
		scan, err := reader.ListNotes(t.Context(), tid, f, listquery.Sort{}, cursor, limit)
		require.NoError(t, err)
		if len(scan.Rows) < limit {
			require.Nil(t, scan.Resume, "a company of three notes is read within the scan budget")
		}
		return scan.Rows
	}
	idsOf := func(rows []query.ConsignmentNoteView) []string {
		out := make([]string, 0, len(rows))
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return out
	}
	after := func(v query.ConsignmentNoteView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.CreatedAt, ID: v.ID}
	}
	all := list(query.NoteListFilter{}, pagination.Cursor{}, 10)
	require.Equal(t, []string{n3.ID().String(), n2.ID().String(), n1.ID().String()}, idsOf(all), "newest first, this company only")

	first := list(query.NoteListFilter{}, pagination.Cursor{}, 2)
	require.Equal(t, []string{n1.ID().String()}, idsOf(list(query.NoteListFilter{}, after(first[1]), 2)), "the page after the cursor, no repeat, no skip")

	require.Equal(t, []string{n2.ID().String()}, idsOf(list(query.NoteListFilter{Statuses: []string{"dispatched"}}, pagination.Cursor{}, 10)))

	ofA := query.NoteListFilter{Leads: query.LeadFilter{Restricted: true, IDs: []string{leadA}}}
	require.Equal(t, []string{n3.ID().String(), n1.ID().String()}, idsOf(list(ofA, pagination.Cursor{}, 10)), "only the notes of the scope's leads, this company only")
	scopedFirst := list(ofA, pagination.Cursor{}, 1)
	require.Equal(t, []string{n1.ID().String()}, idsOf(list(ofA, after(scopedFirst[0]), 1)), "the scoped list pages on the same keyset")
	require.Empty(t, list(query.NoteListFilter{Leads: query.LeadFilter{Restricted: true, IDs: []string{}}}, pagination.Cursor{}, 10), "a restricted filter with no lead matches nothing")

	// W3: every filter answers the same notes to a whole-company read and to a lead-bound one.
	number := all[1].DocketNumber
	require.Equal(t, "DOCKET-1", number)
	from, before := base.Add(time.Minute), base.Add(2*time.Minute)
	sent, notYet := base.Add(3*time.Minute), base.Add(4*time.Minute)
	for name, tc := range map[string]struct {
		filter query.NoteListFilter
		want   []string
	}{
		"two statuses":                {query.NoteListFilter{Statuses: []string{"pending", "dispatched"}}, []string{n3.ID().String(), n2.ID().String(), n1.ID().String()}},
		"a carrier":                   {query.NoteListFilter{Carriers: []string{"DTDC", "BlueDart"}}, []string{n3.ID().String(), n2.ID().String(), n1.ID().String()}},
		"a carrier nobody used":       {query.NoteListFilter{Carriers: []string{"DTDC"}}, []string{}},
		"a reason nothing failed for": {query.NoteListFilter{FailureReasons: []string{"damaged"}}, []string{}},
		"a range of creation":         {query.NoteListFilter{CreatedFrom: &from, CreatedBefore: &before}, []string{n2.ID().String()}},
		"a range of dispatch":         {query.NoteListFilter{DispatchedFrom: &sent, DispatchedBefore: &notYet}, []string{n2.ID().String()}},
		"the start of a docket":       {query.NoteListFilter{Docket: "dock"}, []string{n2.ID().String()}},
		"a docket nobody has":         {query.NoteListFilter{Docket: "zzz"}, []string{}},
	} {
		require.Equal(t, tc.want, idsOf(list(tc.filter, pagination.Cursor{}, 10)), name)
		bound := tc.filter
		bound.Leads = query.LeadFilter{Restricted: true, IDs: []string{leadA, leadB}}
		require.Equal(t, tc.want, idsOf(list(bound, pagination.Cursor{}, 10)), name+", bound to leads")
	}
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
	_, err = owner.Exec(ctx, `INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, box_count, weight_grams, created_at, created_by_membership_id, packed_at, docket_number)
		SELECT gen_random_uuid(), md5('nt0')::uuid, gen_random_uuid(), md5('nl' || (g % 5000))::uuid,
		       (ARRAY['pending','dispatched','in_transit','delivered','failed'])[1 + g % 5], 'BlueDart', 1, 1000,
		       now() - (g || ' minutes')::interval, gen_random_uuid(), now() - (g || ' minutes')::interval, 'D' || g
		FROM generate_series(1, 40000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, box_count, weight_grams, created_at, created_by_membership_id, packed_at, docket_number)
		SELECT gen_random_uuid(), md5('nt' || (1 + g % 5))::uuid, gen_random_uuid(), md5('no' || (g % 2500))::uuid,
		       (ARRAY['pending','dispatched','in_transit','delivered','failed'])[1 + g % 5], 'BlueDart', 1, 1000,
		       now() - (g || ' minutes')::interval, gen_random_uuid(), now() - (g || ' minutes')::interval, 'D' || g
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

	// The company-wide list: each walk reads its own index under the scan budget, and a docket its own.
	walkNamed := func(set map[string]any) map[string]any {
		out := map[string]any{"walk_tenant": tenantID.String(), "statuses": []string{}, "carriers": []string{}, "failure_reasons": []string{},
			"created_from": nil, "dispatched_from": nil, "dispatched_before": nil,
			"scan_budget": pagination.ScanBudget, "page_size": 51, "has_residual": false,
			"cursor_at": pagination.FirstPageSortValue(), "cursor_id": uuid.Max.String()}
		maps.Copy(out, set)
		return out
	}
	walk := func(name, statement, index string, set map[string]any) pgtest.SortGateRow {
		return pgtest.SortGateRow{Name: name, Statement: pgtest.ShippedStatement(t, "sql/consignment_note_walks.sql", statement),
			Named: walkNamed(set), Tenant: tenantID.String(), Modes: []pgtest.PlanMode{pgtest.Custom, pgtest.Generic},
			WantIndexes: []string{index}, ScanBudget: pagination.ScanBudget, StepsColumn: "scanned", PageReads: 51, MinMatched: 1,
			WantIndexCond: map[string]string{index: "ROW(created_at, id) <"}}
	}
	nothing := walk("a carrier nobody used", "WalkNotesCreatedDesc", "idx_cn_tenant_created_keyset", map[string]any{"carriers": []string{"DTDC"}, "has_residual": true})
	nothing.MinMatched, nothing.PageReads, nothing.ScanAtLeast = 0, 0, pagination.ScanBudget
	pgtest.SortGate(t, sharedPG.Pool(), []pgtest.SortGateRow{
		walk("company", "WalkNotesCreatedDesc", "idx_cn_tenant_created_keyset", nil),
		walk("a later page", "WalkNotesCreatedDesc", "idx_cn_tenant_created_keyset", map[string]any{"cursor_at": time.Now().UTC().AddDate(0, 0, -5), "cursor_id": uuid.NewString()}),
		walk("a range of days", "WalkNotesCreatedDesc", "idx_cn_tenant_created_keyset", map[string]any{"created_from": time.Now().UTC().AddDate(0, 0, -9), "cursor_at": time.Now().UTC().AddDate(0, 0, -2), "cursor_id": uuid.Nil.String()}),
		walk("one status", "WalkNotesOfStatusCreatedDesc", "idx_cn_tenant_status_created", map[string]any{"statuses": []string{"in_transit"}}),
		nothing,
	})
	ids51 := make([]string, 51)
	for i := range ids51 {
		ids51[i] = uuid.NewString()
	}
	pgtest.SortGate(t, sharedPG.Pool(), []pgtest.SortGateRow{
		{Name: "the page's rows by id", Statement: pgtest.ShippedStatement(t, "sql/consignment_notes.sql", "ListConsignmentNotesByIDs"),
			Named: map[string]any{"tenant_id": tenantID.String(), "ids": ids51}, Tenant: tenantID.String(),
			Modes: []pgtest.PlanMode{pgtest.Custom, pgtest.Generic}, WantIndexes: []string{"consignment_notes_pkey"}},
		{Name: "a docket", Statement: pgtest.ShippedStatement(t, "sql/consignment_notes.sql", "ListConsignmentNotesPageOfDocket"),
			Named: map[string]any{"tenant_id": tenantID.String(), "docket": "d1234", "statuses": []string{}, "carriers": []string{}, "failure_reasons": []string{},
				"created_from": nil, "created_before": nil, "dispatched_from": nil, "dispatched_before": nil,
				"cursor_created_at": pagination.FirstPageSortValue(), "cursor_id": uuid.Max.String(), "row_limit": 51, "match_cap": 2000},
			Tenant: tenantID.String(), Modes: []pgtest.PlanMode{pgtest.Custom, pgtest.Generic},
			WantIndexes: []string{"idx_dispatch_consignment_notes_tenant_docket"}, WantSorts: 1, SortBound: "the docket's matches", SortRows: 11, MinRows: 11},
		{Name: "a docket's matches counted", Statement: pgtest.ShippedStatement(t, "sql/consignment_notes.sql", "CountConsignmentNotesOfDocket"),
			Named: map[string]any{"tenant_id": tenantID.String(), "docket": "d1234", "cap": 2001}, Tenant: tenantID.String(),
			Modes: []pgtest.PlanMode{pgtest.Custom, pgtest.Generic}, WantIndexes: []string{"idx_dispatch_consignment_notes_tenant_docket"}},
	})

	ofLeads := pgtest.ShippedStatement(t, "sql/consignment_notes.sql", "ListConsignmentNotesPageOfLeads")
	page := func(status string, lead []string) map[string]any {
		statuses := []string{}
		if status != "" {
			statuses = append(statuses, status)
		}
		named := map[string]any{"tenant_id": tenantID, "statuses": statuses, "carriers": []string{}, "failure_reasons": []string{},
			"created_from": nil, "created_before": nil, "dispatched_from": nil, "dispatched_before": nil, "docket": nil,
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
