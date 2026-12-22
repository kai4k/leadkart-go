//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a few short statements.
// arch-test:sql-contract — the Home read of dispatch (home_facts.sql), run on real Postgres under RLS.
// arch-test:raw-sql-reason — the plan gate seeds a realistic company in bulk as the schema owner
//   (set-based SQL) and gathers its statistics as the owner does.
// arch-test:parallel-safe — the State tests mint FRESH tenant_ids on an RLS-scoped table and assert
//   no plan; the plan gate is serial (it changes the shared statistics) and so runs before them.

package adapters_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters"
)

// seedNote writes one consignment note of the customer lead straight into the table (status
// and dates are the point of the test, not the domain transitions) and returns its id.
func seedNote(t *testing.T, tenantID, leadID, status string, created time.Time, expected, dispatched *time.Time) string {
	t.Helper()
	tx, err := dispatchPool(t).Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	rlstest.SetSessionTenant(t, t.Context(), tx, tenantID)
	id := uuid.NewString()
	_, err = tx.Exec(t.Context(), `
		INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, docket_number, box_count, weight_grams,
		                                        expected_delivery_at, dispatched_at, created_at, created_by_membership_id, packed_at,
		                                        dispatch_attempt_id, dispatch_requested_at, dispatch_requested_by, dispatch_failure_code, dispatch_failed_at)
		VALUES ($1, $2, $3, $4, $5, 'Speedline Cargo', 'D-1', 3, 1000, $6, $7, $8, $9, $8,
		        CASE WHEN $5::text IN ('dispatching', 'dispatch_failed') THEN gen_random_uuid() END,
		        CASE WHEN $5::text IN ('dispatching', 'dispatch_failed') THEN $8::timestamptz END,
		        CASE WHEN $5::text IN ('dispatching', 'dispatch_failed') THEN gen_random_uuid() END,
		        CASE WHEN $5::text = 'dispatch_failed' THEN 'order_not_invoiced' ELSE '' END,
		        CASE WHEN $5::text = 'dispatch_failed' THEN $8::timestamptz END)`,
		id, tenantID, uuid.NewString(), leadID, status, expected, dispatched, created, uuid.NewString())
	require.NoError(t, err)
	require.NoError(t, tx.Commit(t.Context()))
	return id
}

func TestHomeFacts_State_CountsWhatWaitsAndWhatIsOnTheRoad_AndListsTheFirstFew(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	facts := adapters.NewHomeFacts(pool, pg.NewTransactor(pool))
	tid, other := uuid.NewString(), uuid.NewString()
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	ago := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }
	day := func(d int) *time.Time { v := now.AddDate(0, 0, d); return &v }
	lead := uuid.NewString

	oldLead := lead()
	oldWaiting := seedNote(t, tid, oldLead, "pending", ago(30), nil, nil)
	seedNote(t, tid, lead(), "pending", ago(2), nil, nil)
	// a note being dispatched and one whose last attempt failed still wait to be sent (design X4E §7)
	seedNote(t, tid, lead(), "dispatching", ago(1), nil, nil)
	seedNote(t, tid, lead(), "dispatch_failed", ago(3), nil, nil)
	late := seedNote(t, tid, lead(), "dispatched", ago(80), day(-2), new(ago(70)))
	seedNote(t, tid, lead(), "in_transit", ago(60), day(1), new(ago(50)))
	seedNote(t, tid, lead(), "in_transit", ago(55), nil, new(ago(40)))
	seedNote(t, tid, lead(), "delivered", ago(200), day(-5), new(ago(190)))
	seedNote(t, tid, lead(), "failed", ago(200), nil, nil)
	seedNote(t, other, lead(), "pending", ago(100), nil, nil)

	got, err := facts.State(t.Context(), tenancy.ID(tid), homefacts.LeadRestriction{}, now, ago(24), 2, 1)
	require.NoError(t, err)
	require.EqualValues(t, 4, got.ToSend, "pending, pending, dispatching and dispatch_failed all wait to be sent")
	require.EqualValues(t, 1, got.ToSendOver, "one waited longer than a day")
	require.EqualValues(t, 3, got.OnRoad, "delivered and failed are off the road")
	require.EqualValues(t, 1, got.Late, "only the dispatched note past its expected date")
	require.Len(t, got.Waiting, 1)
	require.Equal(t, oldWaiting, got.Waiting[0].ID, "the oldest waiting first")
	require.Equal(t, oldLead, got.Waiting[0].CustomerLeadID, "the unrestricted rows carry their lead too")
	require.Len(t, got.Road, 2, "capped")
	require.Equal(t, late, got.Road[0].ID, "the late one leads")
	require.Equal(t, "Speedline Cargo", got.Road[0].Carrier)
	require.False(t, got.Road[0].ExpectedAt.IsZero())
}

// Review RG1-C2 on RG2-I2's column: a restricted scope sees only the notes of its leads (the
// note's own customer_lead_id, the binding of the dispatch list C-3, no order lookup); a scope
// with no lead, or whose leads hold no note, sees none.
func TestHomeFacts_State_UnderARestrictedScope_ReadsOnlyTheNotesOfItsLeads(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	tid := tenancy.ID(uuid.NewString())
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	mine, theirs := uuid.NewString(), uuid.NewString()
	facts := adapters.NewHomeFacts(pool, pg.NewTransactor(pool))
	road := seedNote(t, tid.String(), mine, "in_transit", now.Add(-50*time.Hour), new(now.AddDate(0, 0, -1)), new(now.Add(-40*time.Hour)))
	waiting := seedNote(t, tid.String(), mine, "pending", now.Add(-2*time.Hour), nil, nil)
	seedNote(t, tid.String(), theirs, "in_transit", now.Add(-60*time.Hour), new(now.AddDate(0, 0, -2)), new(now.Add(-50*time.Hour)))
	seedNote(t, tid.String(), theirs, "pending", now.Add(-30*time.Hour), nil, nil)

	got, err := facts.State(t.Context(), tid, homefacts.LeadRestriction{Restricted: true, LeadIDs: []string{mine}}, now, now.AddDate(0, 0, -1), 8, 3)
	require.NoError(t, err)
	require.Equal(t, homefacts.DispatchState{ToSend: 1, OnRoad: 1, Late: 1}, homefacts.DispatchState{ToSend: got.ToSend, ToSendOver: got.ToSendOver, OnRoad: got.OnRoad, Late: got.Late},
		"only the caller's leads' notes are counted")
	require.Len(t, got.Road, 1)
	require.Equal(t, road, got.Road[0].ID)
	require.Equal(t, mine, got.Road[0].CustomerLeadID, "the row names its own customer lead (review FG-M1)")
	require.Len(t, got.Waiting, 1)
	require.Equal(t, waiting, got.Waiting[0].ID)
	require.Equal(t, mine, got.Waiting[0].CustomerLeadID)

	all, err := facts.State(t.Context(), tid, homefacts.LeadRestriction{}, now, now.AddDate(0, 0, -1), 8, 3)
	require.NoError(t, err)
	require.EqualValues(t, 2, all.OnRoad, "the whole company sees both")

	none, err := facts.State(t.Context(), tid, homefacts.LeadRestriction{Restricted: true}, now, now.AddDate(0, 0, -1), 8, 3)
	require.NoError(t, err)
	require.Equal(t, homefacts.DispatchState{}, none, "a scope with no lead sees no note")
	none, err = facts.State(t.Context(), tid, homefacts.LeadRestriction{Restricted: true, LeadIDs: []string{uuid.NewString()}}, now, now.AddDate(0, 0, -1), 8, 3)
	require.NoError(t, err)
	require.Equal(t, homefacts.DispatchState{}, none, "a scope whose leads hold no note sees no note")
}

// realisticNotes is the size of the company the plan gate reads: 5,000 consignment notes (about
// 1% still open, the rest delivered or failed) of realisticLeads customers (five notes each),
// among twenty other companies of 300.
const (
	realisticNotes = 5000
	realisticLeads = 1000
)

// seedRealisticNotes fills the notes of a company the way a real one looks, beside twenty others,
// as the schema owner, and gathers the planner statistics as the owner does (the application role
// does not own the table, and PostgreSQL then skips its ANALYZE with only a warning). The rows go
// away with the test and the statistics are gathered again without them, so they never change the
// statistics another test reads. lead(k) is the company's k-th customer lead.
func seedRealisticNotes(t *testing.T, tid string) (lead func(k int) string) {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one note.
	// Given back before the seed: the compaction is what prices the plan below, and it cannot see rows
	// written after it.
	tail := pgtest.Tail{Seed: "dh", From: 1, To: 5000, Each: 1, Like: tid}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "dispatch.consignment_notes",
		Where: `tenant_id = $1::uuid OR tenant_id IN (SELECT md5('do' || k)::uuid FROM generate_series(1, 20) k)`, Args: []any{tid}},
		tail.Rows("dispatch.consignment_notes"))
	_, err = owner.Exec(ctx, `
		INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, docket_number, box_count, weight_grams,
		                                        expected_delivery_at, dispatched_at, created_at, created_by_membership_id, packed_at)
		SELECT gen_random_uuid(), c.id, gen_random_uuid(), md5('dl' || c.id || (g % c.leads))::uuid,
		       CASE WHEN g % 100 = 0 THEN 'pending' WHEN g % 100 = 1 THEN 'in_transit' WHEN g % 100 = 2 THEN 'dispatched'
		            WHEN g % 100 = 3 THEN 'failed' ELSE 'delivered' END,
		       'Speedline Cargo', 'CN-' || g, 3, 1000,
		       timestamptz '2026-01-01' + g * interval '80 minutes' + interval '5 days',
		       timestamptz '2026-01-01' + g * interval '80 minutes' + interval '1 day',
		       timestamptz '2026-01-01' + g * interval '80 minutes', md5('dm')::uuid, timestamptz '2026-01-01' + g * interval '80 minutes'
		FROM (SELECT $1::uuid AS id, $2::int AS n, $3::int AS leads
		      UNION ALL SELECT md5('do' || k)::uuid, 300, 60 FROM generate_series(1, 20) k) c
		CROSS JOIN LATERAL generate_series(1, c.n) g`, tid, realisticNotes, realisticLeads)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "dispatch.consignment_notes") // and analysed
	return func(k int) string {
		var id string
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5('dl' || $1::uuid || $2::text)::uuid::text`, tid, strconv.Itoa(k)).Scan(&id))
		return id
	}
}

// The Home statements as the application runs them, under RLS, planned custom and generic on a
// realistic company, for every scope (RG1-C2 on RG2-I2's column), no `enable_*` switch set, a
// sequential scan failing, beside a tail of 5,000 small companies (lane ST). The whole company lists its
// rows through the partial index of the rows' statuses in the listed order (bounded by its live work, the
// open notes, and by the row limit; no Sort), and counts its open notes through idx_cn_tenant_status_created
// or the open-notes index (see below). A scope (a rep's own: 30 of the company's 1,000
// customers, 150 notes; a team's: 800) counts through exactly idx_cn_tenant_lead_open, the
// partial index of the open notes by lead (review FG-M2: bounded by the scope's open queue,
// about 1% of its history, under a custom and a generic plan alike; without it the generic
// counts, which cannot see the lead array's size, walked every note the scope's leads ever had
// and fetched each one's heap row to test the status), and lists its rows one lead at a time through
// the lead's partial index of the rows' statuses in the listed order (no Sort per lead). The company
// keyset, idx_cn_tenant_lead_created (the whole history), the (tenant, order) key or a sequential scan fails.
func TestHomeFacts_Statements_UseTheirOwnIndex(t *testing.T) {
	pool := dispatchPool(t)
	tid := uuid.NewString()
	lead := seedRealisticNotes(t, tid)
	leads := func(n int) []string {
		out := make([]string, 0, n)
		for k := range n {
			out = append(out, lead(k))
		}
		return out
	}
	own, team := leads(30), leads(800)

	newest := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(realisticNotes * 80 * time.Minute)
	company, scoped := []string{"idx_cn_tenant_status_created"}, []string{"idx_cn_tenant_lead_open"}
	cases := []struct {
		scope string
		ofLds bool // the lead-scoped twin of each statement
		leads []string
		allow []string // the plan reads exactly one of these indexes, custom and generic
	}{
		{"whole company", false, nil, company},
		{"own scope", true, own, scoped},
		{"team scope", true, team, scoped},
	}
	for _, tc := range cases {
		named := map[string]any{"tenant_id": tid, "now": newest, "send_cutoff": newest.AddDate(0, 0, -1), "row_limit": int32(8)}
		if tc.ofLds {
			named["lead_ids"] = tc.leads
		}
		for _, base := range []string{"HomeDispatchCounts", "HomeRoadRows", "HomeWaitingRows"} {
			name := base
			allow := tc.allow
			if tc.ofLds {
				name += "OfLeads"
				if base != "HomeDispatchCounts" {
					// A scope's rows read each lead's road or waiting notes by the lead, through the lead's partial
					// index of those statuses in the listed order (lane ST, migration 20261214400004): bounded by the
					// scope's open notes, never a walk of the company's open notes filtered by lead.
					allow = map[string][]string{"HomeRoadRows": {"idx_cn_tenant_lead_road"}, "HomeWaitingRows": {"idx_cn_tenant_lead_waiting"}}[base]
				}
			}
			if !tc.ofLds && base != "HomeDispatchCounts" {
				// The whole company's rows walk the partial index of their own statuses in the order they are
				// listed and stop at the row limit (lane ST, migration 20261214400004): bounded by the company's
				// live work, its open notes, never its history; no Sort.
				allow = map[string][]string{"HomeRoadRows": {"idx_cn_tenant_road_expected"}, "HomeWaitingRows": {"idx_cn_tenant_waiting_created"}}[base]
			}
			if !tc.ofLds && base == "HomeDispatchCounts" {
				// The company's counts read exactly its open notes either way: through the status key, or
				// through idx_cn_tenant_lead_open, whose predicate is the statement's status list and whose
				// key leads with the company. The planner takes the smaller index: the partial one once its
				// pages are compact (an earlier gate's dead rows left it the larger, and status won only
				// then). Both are bounded by the company's open notes, never by its history.
				allow = []string{"idx_cn_tenant_status_created", "idx_cn_tenant_lead_open"}
			}
			st := pgtest.ShippedStatement(t, "sql/home_facts.sql", name)
			args := st.Args(t, nil, named)
			for mode, plan := range map[string]func(pgx.Tx) (string, error){
				"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(t.Context(), tx, args...) },
				"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(t.Context(), tx, args...) },
			} {
				tx, err := pool.Begin(t.Context())
				require.NoError(t, err)
				rlstest.SetSessionTenant(t, t.Context(), tx, tid)
				got, err := plan(tx)
				require.NoError(t, tx.Rollback(t.Context()))
				require.NoError(t, err)
				// the plan text binds 800 ids for a team: name the indexes, not the whole plan
				read := pgtest.IndexNames(got)
				assert.True(t, len(read) == 1 && slices.Contains(allow, read[0]),
					"%s, %s (%s) reads %v, want exactly one of %v", name, tc.scope, mode, read, allow)
				assert.False(t, strings.Contains(got, `"Node Type": "Seq Scan"`), "%s, %s (%s) seq-scans", name, tc.scope, mode)
				switch {
				case tc.ofLds && base != "HomeDispatchCounts":
					// each lead's rows come in the listed order: the only Sort is the scope's rows' own
					requireReadsPerLead(t, got, allow[0], 1, name+", "+tc.scope+" ("+mode+")")
				case tc.ofLds:
					// the scope's counts read the scope's leads: the company and the leads fixed in the index
					// condition (lane ST: a list of leads read beside the tail), never the company's open notes
					pgtest.ParsePlan(t, got).Walk(func(n pgtest.PlanNode) {
						if n.IndexName != "" {
							assert.Contains(t, n.IndexCond, "tenant_id = ", "%s, %s (%s) reads %s without the company fixed", name, tc.scope, mode, n.IndexName)
							assert.Contains(t, n.IndexCond, "customer_lead_id = ", "%s, %s (%s) reads %s without the leads fixed", name, tc.scope, mode, n.IndexName)
						}
					})
				case !tc.ofLds && base != "HomeDispatchCounts":
					assert.NotContains(t, got, `"Node Type": "Sort"`, "%s, %s (%s) sorts the company's open notes instead of walking its index:\n%s", name, tc.scope, mode, got)
				}
			}
		}
	}
}
