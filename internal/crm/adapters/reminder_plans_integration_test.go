//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 60,000 leads and 60,000 reminders as the schema owner and reads the plans of the
// SHIPPED statement text (read out of the sqlc file); the repository inserts one aggregate at a time.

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
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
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
func seedReminderCompanies(t *testing.T, prefix, reminders string) {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	companies := "tenant_id IN (SELECT md5($1::text ||'t' || g)::uuid FROM generate_series(0, 5) g)"
	tail := crmTail(prefix+"t", 6)
	sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.reminders", Where: companies, Args: []any{prefix}}, tail.Rows("crm.reminders"),
		pgtest.Rows{Table: "crm.crm_leads", Where: companies, Args: []any{prefix}}, tail.Rows("crm.crm_leads"))
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, assignee_membership_id, created_at)
		SELECT md5($1::text ||'l' || g)::uuid, md5($1::text ||'t' || (g % 6))::uuid, 'new', 'warm', 'Store ' || g, '+9195' || lpad(g::text, 8, '0'),
		       CASE WHEN g % 10 <> 0 THEN md5($1::text ||'a' || (g % 400))::uuid END, now() - (g || ' minutes')::interval
		FROM generate_series(0, 59999) g`, prefix)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, reminders, prefix)
	require.NoError(t, err)
	// beside the long tail of one-lead companies (crmTail), which also gathers both tables' statistics
	pgtest.SeedTail(t, owner, tail, "crm.crm_leads", "crm.reminders")
}

func TestPendingRemindersList_TenantPredicateKeepsAnIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	seedReminderCompanies(t, "g", `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at)
		SELECT gen_random_uuid(), md5($1::text ||'t' || (g % 6))::uuid, md5($1::text ||'l' || (g % 3000))::uuid, md5($1::text ||'a' || (g % 400))::uuid,
		       'manual', 'pending', now() + (g || ' minutes')::interval, now()
		FROM generate_series(1, 60000) g`)
	var tenantID uuid.UUID
	require.NoError(t, sharedPG.Pool().QueryRow(ctx, `SELECT md5('gt0')::uuid`).Scan(&tenantID))

	st := pgtest.ShippedStatement(t, "sql/reminders.sql", "ListPendingRemindersPage")
	args := st.Args(t, []any{tenantID}, map[string]any{"lead_unassigned": false, "page_size": 51})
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
		require.NotContains(t, got, "Seq Scan", "%s plan scans the whole table:\n%s", mode, got)
	}
}

// The lead page's closed reminders (sent or cancelled, newest closed first): the read is served by the
// (tenant, lead, closed instant, id) index under a custom AND a generic plan, never a scan of the table.
func TestClosedLeadRemindersRead_UsesItsIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	seedReminderCompanies(t, "c", `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at, sent_at, marked_sent_by_membership_id)
		SELECT gen_random_uuid(), md5($1::text ||'t' || (g % 6))::uuid, md5($1::text ||'l' || (g % 3000))::uuid, md5($1::text ||'a' || (g % 400))::uuid,
		       'manual', 'sent', now() + (g || ' minutes')::interval, now(), now() - (g || ' minutes')::interval, md5($1::text ||'a' || (g % 400))::uuid
		FROM generate_series(1, 60000) g`)
	var tenantID, leadID uuid.UUID
	require.NoError(t, sharedPG.Pool().QueryRow(ctx, `SELECT md5('ct0')::uuid, md5('cl0')::uuid`).Scan(&tenantID, &leadID))

	st := pgtest.ShippedStatement(t, "sql/reminders.sql", "ListClosedRemindersPageByLead")
	args := st.Args(t, []any{tenantID, leadID}, map[string]any{"page_size": 51})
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
	ctx := t.Context()
	// 6 companies x 10,000 pending reminders: 400 assignees each, 1 in 20 held for a stand-in
	seedReminderCompanies(t, "r", `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at, responsible_membership_id, lead_owner_membership_id)
		SELECT gen_random_uuid(), md5($1::text ||'t' || (g % 6))::uuid, md5($1::text ||'l' || (g % 3000))::uuid, md5($1::text ||'a' || (g % 400))::uuid,
		       'manual', 'pending', now() + (g || ' minutes')::interval, now(),
		       CASE WHEN g % 20 = 0 THEN md5($1::text ||'s' || (g % 40))::uuid END,
		       CASE WHEN (g % 3000) % 10 <> 0 THEN md5($1::text ||'a' || ((g % 3000) % 400))::uuid END
		FROM generate_series(1, 60000) g`)
	var tenantID, mine, owner, lead, leadOwner, otherLeadOwner uuid.UUID
	require.NoError(t, sharedPG.Pool().QueryRow(ctx, `SELECT md5('rt0')::uuid, md5('rs0')::uuid, md5('ra0')::uuid, md5('rl0')::uuid, md5('ra6')::uuid, md5('ra12')::uuid`).
		Scan(&tenantID, &mine, &owner, &lead, &leadOwner, &otherLeadOwner))
	ownersOf := func(n int) []uuid.UUID { // the assignees a team filter names: most of the team's reminders belong to others
		rows, err := sharedPG.Pool().Query(ctx, `SELECT md5('ra' || k)::uuid FROM generate_series(0, $1::int - 1) k`, n)
		require.NoError(t, err)
		out, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		require.NoError(t, err)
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
	pgtest.SortGate(t, sharedPG.Pool(), rows)
}

// Fix wave 2 F1 and F2: the follow-ups read is bounded by the page, not by the company or the team. A company with
// 100,000 pending reminders over 500 leads, a 200-member team (the leads that hold reminders average 500 each over their owner) and ONLY 3 leads in the
// pool (whose 600 reminders are due last): every arm of a scoped read (each member's, the pool's) is one seek on its partial index,
// no Sort, no join, no Seq Scan, the rows it reads are the page's (51), and the buffers it touches are a page's, not
// the company's (the shape this replaces read the whole pending set: 82,342 buffers for 3 rows).
func TestFollowUps_EachArmReadsAPageNotTheCompany(t *testing.T) {
	ctx := t.Context()
	seedReminderCompanies(t, "b", `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at)
		SELECT gen_random_uuid(), md5($1::text ||'t0')::uuid, md5($1::text ||'l' || ((g % 500) * 6))::uuid, md5($1::text ||'a' || (g % 400))::uuid,
		       'manual', 'pending',
		       CASE WHEN (g % 500) IN (0, 10, 20) THEN now() + interval '1000 days' + (g || ' minutes')::interval ELSE now() + (g || ' minutes')::interval END,
		       now()
		FROM generate_series(1, 100000) g`)
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// three pool leads in company 0 (its leads 0, 60 and 120); the other 497 are given to 200 members; each reminder carries its lead's owner
	_, err = owner.Exec(ctx, `UPDATE crm.crm_leads l SET assignee_membership_id = md5('bm' || (n.rn % 200))::uuid
		FROM (SELECT id, row_number() OVER (ORDER BY id) AS rn FROM crm.crm_leads
		      WHERE tenant_id = md5('bt0')::uuid AND id NOT IN (md5('bl0')::uuid, md5('bl60')::uuid, md5('bl120')::uuid)) n
		WHERE l.id = n.id`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `UPDATE crm.crm_leads SET assignee_membership_id = NULL WHERE id IN (md5('bl0')::uuid, md5('bl60')::uuid, md5('bl120')::uuid)`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `UPDATE crm.reminders r SET lead_owner_membership_id = l.assignee_membership_id
		FROM crm.crm_leads l WHERE l.id = r.lead_id AND r.tenant_id = md5('bt0')::uuid`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `VACUUM (ANALYZE) crm.reminders`)
	require.NoError(t, err)
	pgtest.Seeded(t, owner, "crm.reminders") // the seed's updates changed the table's pages: the gate records the statistics it plans over
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('bt0')::uuid`).Scan(&tenantID))
	var members []uuid.UUID
	rowsM, err := owner.Query(ctx, `SELECT DISTINCT assignee_membership_id FROM crm.crm_leads WHERE tenant_id = $1 AND assignee_membership_id IS NOT NULL ORDER BY 1`, tenantID)
	require.NoError(t, err)
	members, err = pgx.CollectRows(rowsM, pgx.RowTo[uuid.UUID])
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
	holderRows, err := owner.Query(ctx, `SELECT DISTINCT lead_owner_membership_id FROM crm.reminders WHERE tenant_id = $1 AND state = 'pending' AND lead_owner_membership_id IS NOT NULL`, tenantID)
	require.NoError(t, err)
	holderIDs, err := pgx.CollectRows(holderRows, pgx.RowTo[uuid.UUID])
	require.NoError(t, err)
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
	pgtest.SortGate(t, sharedPG.Pool(), rows)

	// through the adapter: the team and the pool in one page, in the order the database would give them
	repo := adapters.NewReminderRepository(sharedPG.Pool(), pg.NewTransactor(sharedPG.Pool()))
	scope := append(slices.Collect(func(yield func(string) bool) {
		for _, m := range members {
			if !yield(m.String()) {
				return
			}
		}
	}), crmlead.UnassignedPool)
	got, err := repo.ListFollowUps(withTenantCtxFromString(ctx, tenantID.String()), tenant.ID(tenantID.String()), reminder.FollowUpFilter{LeadScope: scope},
		listquery.Sort{Key: "due", Dir: listquery.Asc}, pagination.Cursor{}, 50)
	require.NoError(t, err)
	require.Len(t, got.Items, 50)
	require.True(t, got.HasMore)
	wantRows, err := owner.Query(ctx, `SELECT r.id FROM crm.reminders r JOIN crm.crm_leads l ON l.id = r.lead_id
		WHERE r.tenant_id = $1 AND r.state = 'pending' ORDER BY r.due_at, r.id LIMIT 50`, tenantID)
	require.NoError(t, err)
	want, err := pgx.CollectRows(wantRows, pgx.RowTo[uuid.UUID])
	require.NoError(t, err)
	var gotIDs []uuid.UUID
	for _, r := range got.Items {
		gotIDs = append(gotIDs, uuid.MustParse(r.ID().String()))
	}
	start := time.Now()
	_, err = repo.ListFollowUps(withTenantCtxFromString(ctx, tenantID.String()), tenant.ID(tenantID.String()), reminder.FollowUpFilter{LeadScope: scope}, listquery.Sort{Key: "due", Dir: listquery.Asc}, pagination.Cursor{}, 50)
	require.NoError(t, err)
	t.Logf("one page of the 200-member team and the pool: %s", time.Since(start))
	require.Equal(t, want, gotIDs, "a scope of the whole team and the pool is the company's first page")
}

// AC3b fix wave 3 (N4): a search that found more than adapters.MaxLeadSeeks leads is ONE walk over them, never a seek per lead and owner: the
// company's walk, the leads (lead_id = ANY) a residual of it, so a search that names a handful of the company's leads reads up to the scan budget
// and answers the short page it has. The "a lead" rows of TestFollowUps_WalksReadTheirIndex gate the walks up to the cap, one per lead.
func TestFollowUps_ASearchOfManyLeadsIsOneBoundedRead(t *testing.T) {
	ctx := t.Context()
	seedReminderCompanies(t, "q", `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at, responsible_membership_id, lead_owner_membership_id)
		SELECT gen_random_uuid(), md5($1::text ||'t' || (g % 6))::uuid, md5($1::text ||'l' || (g % 3000))::uuid, md5($1::text ||'a' || (g % 400))::uuid,
		       'manual', 'pending', now() + (g || ' minutes')::interval, now(), NULL, NULL
		FROM generate_series(1, 60000) g`)
	var tenantID uuid.UUID
	require.NoError(t, sharedPG.Pool().QueryRow(ctx, `SELECT md5('qt0')::uuid`).Scan(&tenantID))
	// company 0's leads are those l with l % 6 = 0 (3,000 of them, with 10,000 reminders); a search names 25 or 100 of them, the ones a name or a phone
	// starts: a handful of the company's leads, as a search is
	leadsOf := func(n int) []uuid.UUID {
		rows, err := sharedPG.Pool().Query(ctx, `SELECT md5('ql' || (g * 6))::uuid FROM generate_series(0, $1::int - 1) g`, n)
		require.NoError(t, err)
		leads, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		require.NoError(t, err)
		return leads
	}
	var rows []pgtest.SortGateRow
	for _, desc := range []bool{false, true} {
		for _, n := range []int{25, 100} {
			rows = append(rows, followUpWalkRow(t, fmt.Sprintf("%d leads", n), tenantID, desc, "idx_crm_reminders_tenant_pending_due",
				map[string]any{"seek_leads": leadsOf(n), "has_residual": true}, n == 25))
		}
	}
	pgtest.SortGate(t, sharedPG.Pool(), rows)
}
