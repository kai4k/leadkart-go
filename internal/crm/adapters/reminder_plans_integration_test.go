//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest/seeddb"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// Review G4 final M-14, the measured decision for the catch-all list that stays: the general pending
// list (lead / assignee / type filters) keeps its "$n IS NULL OR ..." arms, because each arm only
// narrows a set that is already one company's pending reminders. The gate below pins that the
// tenant predicate alone keeps an INDEX under both plan modes (never a Seq Scan across companies),
// so the cost of a generic plan is bounded by one company's pending set, not the platform's.
// seedReminderCompanies writes, as the schema owner with the foreign keys off (the plan, not the graph,
// is under test), six companies' leads (10,000 each, one in ten unassigned) and runs reminders, an
// INSERT ... SELECT over generate_series(1, 60000) g that files reminder g under company g % 6 and lead
// g % 3000 of the prefix. The leads are seeded too: the lead-scope arm reads crm_leads, and without
// them its plan was priced on whatever that table held when the gate ran. The statistics of both
// tables are gathered as the owner, and the rows, pages and statistics go back after the test.
func seedReminderCompanies(t *testing.T, prefix string, reminders func(*seeddb.Queries, context.Context, string) error) {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := crmTail(prefix+"t", 6)
	q := seeddb.New(owner)
	require.NoError(t, q.SeedReplicaRole(ctx))
	require.NoError(t, q.SeedCompanyLeads(ctx, prefix))
	require.NoError(t, reminders(q, ctx, prefix))
	// beside the long tail of one-lead companies (crmTail), which also gathers both tables' statistics
	pgtest.SeedTail(t, owner, tail, "crm.crm_leads", "crm.reminders")
}

func TestPendingRemindersList_TenantPredicateKeepsAnIndexUnderCustomAndGenericPlans(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	seedReminderCompanies(t, "g", (*seeddb.Queries).SeedRemindersPending)
	tenantID := crmtest.SeedUUID("gt0")

	st := pgtest.ShippedStatement(t, "sql/reminders.sql", "ListPendingRemindersPage")
	args := st.Args(t, []any{tenantID}, map[string]any{"lead_unassigned": false, "page_size": 51})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
	} {
		tx, err := sharedPG.Pool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenancy.ID(tenantID.String()))
		got, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		require.NotContains(t, got, "Seq Scan", "%s plan scans the whole table:\n%s", mode, got)
	}
}

// The lead page's closed reminders (sent or cancelled, newest closed first): the read is served by the
// (tenant, lead, closed instant, id) index under a custom AND a generic plan, never a scan of the table.
func TestClosedLeadRemindersRead_UsesItsIndexUnderCustomAndGenericPlans(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	seedReminderCompanies(t, "c", (*seeddb.Queries).SeedRemindersSent)
	tenantID, leadID := crmtest.SeedUUID("ct0"), crmtest.SeedUUID("cl0")

	st := pgtest.ShippedStatement(t, "sql/reminders.sql", "ListClosedRemindersPageByLead")
	args := st.Args(t, []any{tenantID, leadID}, map[string]any{"page_size": 51})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
	} {
		tx, err := sharedPG.Pool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenancy.ID(tenantID.String()))
		got, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		require.Contains(t, got, "idx_crm_reminders_tenant_lead_closed", "%s plan does not use the closed-reminders index:\n%s", mode, got)
		require.NotContains(t, got, "Seq Scan", "%s plan scans the whole table:\n%s", mode, got)
	}
}

// followUpWalkRow is one gate row of a follow-ups walk: the statement of the sort, bound as the reader binds it (walk names the index, a read
// that judges any filter by a residual says so in has_residual), held to the scan budget and to its own step count, and to the keyset in the
// Index Cond of its index. A walk with no residual is held to its page; a row whose seed spends the budget proves the seed reaches it, and one
// whose seed matches proves the walk found something within it.
func followUpWalkRow(t *testing.T, name string, tenantID uuid.UUID, desc bool, index string, over map[string]any, spends bool) pgtest.SortGateRow {
	t.Helper()
	statement, keyset := "WalkFollowUpsByDueAsc", "ROW(due_at, id) >"
	if desc {
		statement, keyset = "WalkFollowUpsByDueDesc", "ROW(due_at, id) <"
	}
	named := map[string]any{
		"tenant_id": tenantID, "walk": "company", "scoped": false, "scope_members": []uuid.UUID{}, "scope_pool": false, "has_residual": false,
		"scan_budget": pagination.ScanBudget, "page_size": 51, "cursor_time": pagination.FirstPageTime(desc), "cursor_id": uuid.Nil,
	}
	if desc {
		named["cursor_id"] = uuid.Max
	}
	maps.Copy(named, over)
	row := pgtest.SortGateRow{
		Name: statement + " " + name, Statement: pgtest.ShippedStatement(t, "sql/crm_follow_ups.sql", statement), Named: named, Tenant: tenantID.String(),
		Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{index}, ScanBudget: pagination.ScanBudget, StepsColumn: "scanned",
		PlanChecks: []func(testing.TB, pgtest.PlanMode, string){func(t testing.TB, _ pgtest.PlanMode, plan string) {
			t.Helper()
			found := false
			pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
				found = found || (n.IndexName == index && strings.Contains(n.IndexCond, keyset))
			})
			if !found {
				t.Errorf("%q is in no Index Cond of %s (it would be read as a Filter):\n%s", keyset, index, plan)
			}
		}},
	}
	if named["has_residual"] == false {
		row.PageReads = named["page_size"].(int)
	}
	if spends {
		row.ScanAtLeast = pagination.ScanBudget
	} else {
		row.MinMatched = 1
	}
	return row
}

// The follow-ups worklist reads the pending reminders in due order, either way, as a walk of the one index that serves its axis under the list
// scan budget (ADR 0089, LIST SCAN BUDGET): a recursive LIMIT 1 seek per index entry, every filter the index does not serve a residual of the
// row each seek returns, at most scan_budget + 1 entries read and never a Sort. The company's pending index, one assignee's, the reminders held
// for a member, one lead owner's, the pool's, and one lead's range of the lead index; the reader runs custom plans (JoinTxPgxTenantSnapshot), so
// the statement's `walk` selector folds away.
func TestFollowUps_WalksReadTheirIndex(t *testing.T) {
	t.Parallel()
	// 6 companies x 10,000 pending reminders: 400 assignees each, 1 in 20 held for a stand-in
	seedReminderCompanies(t, "r", (*seeddb.Queries).SeedRemindersWalks)
	tenantID, mine, owner, lead, leadOwner, otherLeadOwner := crmtest.SeedUUID("rt0"), crmtest.SeedUUID("rs0"), crmtest.SeedUUID("ra0"), crmtest.SeedUUID("rl0"), crmtest.SeedUUID("ra6"), crmtest.SeedUUID("ra12")
	ownersOf := func(n int) []uuid.UUID { // the assignees a team filter names: most of the team's reminders belong to others
		out := make([]uuid.UUID, n)
		for k := range out {
			out[k] = crmtest.SeedUUID(fmt.Sprintf("ra%d", k))
		}
		return out
	}

	const (
		company, assignee, held = "idx_crm_reminders_tenant_pending_due", "idx_crm_reminders_pending_assignee_due", "idx_crm_reminders_pending_responsible_due"
		ownerIdx, pool, byLead  = "idx_crm_reminders_owner_pending_due", "idx_crm_reminders_pool_pending_due", "idx_crm_reminders_tenant_lead_due"
	)
	var rows []pgtest.SortGateRow
	for _, desc := range []bool{false, true} {
		add := func(name, index string, over map[string]any, spends bool) {
			rows = append(rows, followUpWalkRow(t, name, tenantID, desc, index, over, spends))
		}
		add("no filter", company, nil, false)
		add("a type", company, map[string]any{"types": []string{"manual"}, "has_residual": true}, false)
		add("a type nothing has", company, map[string]any{"types": []string{"cancelled-by-nobody"}, "has_residual": true}, true)
		add("due range", company, map[string]any{"due_from": time.Now().Add(1000 * time.Minute), "due_to": time.Now().Add(20000 * time.Minute)}, false)
		// "mine" is two walks merged by the reader: the reminders assigned to the member and the ones held for them (their assignee has left)
		add("mine held", held, map[string]any{"walk": "held", "walk_member": mine, "mine": mine}, false)
		add("mine assigned", assignee, map[string]any{"walk": "assignee", "walk_member": owner, "mine": owner}, false)
		add("an owner", assignee, map[string]any{"walk": "assignee", "walk_member": owner}, false)
		// a team filter wider than the walks the reader makes is the company's walk, the owners its residual
		add("many owners", company, map[string]any{"owners": ownersOf(25), "has_residual": true}, false)
		// a caller with a lead scope walks one lead owner at a time on that owner's own partial index, and the pool on its own: the owner of a
		// reminder's lead is projected onto the reminder, so the scope is the seek's own
		add("a lead owner", ownerIdx, map[string]any{"walk": "owner", "walk_member": leadOwner, "scoped": true, "scope_members": []uuid.UUID{leadOwner}}, false)
		add("the pool", pool, map[string]any{"walk": "pool", "scoped": true, "scope_pool": true}, false)
		add("a scope too wide for a walk each", company, map[string]any{"scoped": true, "scope_members": []uuid.UUID{leadOwner, otherLeadOwner}, "has_residual": true}, true)
		// a search that found leads is one walk per lead, on that lead's own range of the lead index (every state: the pending state is its residual)
		add("a lead", byLead, map[string]any{"walk": "lead", "walk_lead": lead, "has_residual": true}, false)
	}
	require.Len(t, rows, 24, "12 walks, each in both directions: a dropped row is a walk no longer gated")
	pgtest.SortGate(t, sharedPG.Pool(t), rows)
}

// Fix wave 2 F1 and F2: the follow-ups read is bounded by the page, not by the company or the team. A company with
// 100,000 pending reminders over 500 leads, a 200-member team (the leads that hold reminders average 500 each over their owner) and ONLY 3 leads in the
// pool (whose 600 reminders are due last): every arm of a scoped read (each member's, the pool's) is one seek on its partial index,
// no Sort, no join, no Seq Scan, the rows it reads are the page's (51), and the buffers it touches are a page's, not
// the company's (the shape this replaces read the whole pending set: 82,342 buffers for 3 rows).
func TestFollowUps_EachArmReadsAPageNotTheCompany(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	seedReminderCompanies(t, "b", (*seeddb.Queries).SeedRemindersOfATeam)
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// three pool leads in company 0 (its leads 0, 60 and 120); the other 497 are given to 200 members; each reminder carries its lead's owner
	q := seeddb.New(owner)
	require.NoError(t, q.SeedTeamLeadOwners(ctx))
	require.NoError(t, q.SeedPoolLeadsOfATeam(ctx))
	require.NoError(t, q.SeedReminderLeadOwners(ctx))
	require.NoError(t, q.VacuumAnalyzeReminders(ctx))
	pgtest.Seeded(t, owner, "crm.reminders") // the seed's updates changed the table's pages: the gate records the statistics it plans over
	tenantID := crmtest.SeedUUID("bt0")
	memberIDs, err := q.LeadAssigneesOf(ctx, tenantID.String())
	require.NoError(t, err)
	members := crmtest.ParseUUIDs(memberIDs)
	require.NoError(t, err)
	require.Len(t, members, 200, "the seed holds a 200-member team")

	// every member of the team and the pool: one walk on the member's own partial index, no Sort, no join, no Seq Scan, the entries it reads are the
	// page's (51, exactly its steps), whatever the company holds (the shape the walks replace read the whole pending set: 82,342 buffers for 3 rows)
	var rows []pgtest.SortGateRow
	for _, desc := range []bool{false, true} {
		for _, m := range members {
			rows = append(rows, followUpWalkRow(t, m.String(), tenantID, desc, "idx_crm_reminders_owner_pending_due",
				map[string]any{"walk": "owner", "walk_member": m, "scoped": true, "scope_members": []uuid.UUID{m}}, false))
		}
		rows = append(rows, followUpWalkRow(t, "the pool", tenantID, desc, "idx_crm_reminders_pool_pending_due", map[string]any{"walk": "pool", "scoped": true, "scope_pool": true}, false))
	}
	// a member whose leads hold a pending reminder must read (asked of the seeded table, not assumed); one that holds none reads nothing
	holderTexts, err := q.PendingReminderLeadOwnersOf(ctx, tenantID.String())
	require.NoError(t, err)
	holderIDs := crmtest.ParseUUIDs(holderTexts)
	require.NotEmpty(t, holderIDs, "the seed gives some members reminders")
	holders := map[uuid.UUID]bool{}
	for _, h := range holderIDs {
		holders[h] = true
	}
	for i := range rows {
		rows[i].MinMatched = 0
		if m, ok := rows[i].Named["walk_member"].(uuid.UUID); (ok && holders[m]) || rows[i].Named["walk"] == "pool" { // the pool's 3 leads hold 600
			rows[i].MinMatched = 1
		}
	}
	pgtest.SortGate(t, sharedPG.Pool(t), rows)

	// through the adapter: the team and the pool in one page, in the order the database would give them
	repo := adapters.NewReminderRepository(sharedPG.Pool(t), pg.NewTransactor(sharedPG.Pool(t)))
	scope := append(slices.Collect(func(yield func(string) bool) {
		for _, m := range members {
			if !yield(m.String()) {
				return
			}
		}
	}), crmlead.UnassignedPool)
	got, err := repo.ListFollowUps(withTenantCtxFromString(ctx, tenantID.String()), tenancy.ID(tenantID.String()), reminder.FollowUpFilter{LeadScope: scope},
		listquery.Sort{Key: "due", Dir: listquery.Asc}, pagination.Cursor{}, 50)
	require.NoError(t, err)
	require.Len(t, got.Items, 50)
	require.True(t, got.HasMore)
	wantTexts, err := q.FirstPendingReminderIDsOf(ctx, tenantID.String())
	require.NoError(t, err)
	want := crmtest.ParseUUIDs(wantTexts)
	var gotIDs []uuid.UUID
	for _, r := range got.Items {
		gotIDs = append(gotIDs, uuid.MustParse(r.ID().String()))
	}
	start := time.Now()
	_, err = repo.ListFollowUps(withTenantCtxFromString(ctx, tenantID.String()), tenancy.ID(tenantID.String()), reminder.FollowUpFilter{LeadScope: scope}, listquery.Sort{Key: "due", Dir: listquery.Asc}, pagination.Cursor{}, 50)
	require.NoError(t, err)
	t.Logf("one page of the 200-member team and the pool: %s", time.Since(start))
	require.Equal(t, want, gotIDs, "a scope of the whole team and the pool is the company's first page")
}

// AC3b fix wave 3 (N4): a search that found more than adapters.MaxLeadSeeks leads is ONE walk over them, never a seek per lead and owner: the
// company's walk, the leads (lead_id = ANY) a residual of it, so a search that names a handful of the company's leads reads up to the scan budget
// and answers the short page it has. The "a lead" rows of TestFollowUps_WalksReadTheirIndex gate the walks up to the cap, one per lead.
func TestFollowUps_ASearchOfManyLeadsIsOneBoundedRead(t *testing.T) {
	t.Parallel()
	seedReminderCompanies(t, "q", (*seeddb.Queries).SeedRemindersManyLeads)
	tenantID := crmtest.SeedUUID("qt0")
	// company 0's leads are those l with l % 6 = 0 (3,000 of them, with 10,000 reminders); a search names 25 or 100 of them, the ones a name or a phone
	// starts: a handful of the company's leads, as a search is
	leadsOf := func(n int) []uuid.UUID {
		leads := make([]uuid.UUID, n)
		for g := range leads {
			leads[g] = crmtest.SeedUUID(fmt.Sprintf("ql%d", g*6))
		}
		return leads
	}
	var rows []pgtest.SortGateRow
	for _, desc := range []bool{false, true} {
		for _, n := range []int{25, 100} {
			rows = append(rows, followUpWalkRow(t, fmt.Sprintf("%d leads", n), tenantID, desc, "idx_crm_reminders_tenant_pending_due",
				map[string]any{"seek_leads": leadsOf(n), "has_residual": true}, n == 25))
		}
	}
	require.Len(t, rows, 4, "25 and 100 leads, each in both directions")
	pgtest.SortGate(t, sharedPG.Pool(t), rows)
}
