//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 60,000 leads and 60,000 reminders as the schema owner and reads the plans of the
// SHIPPED statement text (read out of the sqlc file); the repository inserts one aggregate at a time.

package adapters_test

import (
	"context"
	"encoding/json"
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

// The follow-ups worklist reads a company's pending reminders in due order, either way, through the one index
// built for it whatever filter narrows it, an owner through that owner's own partial index, and a member's
// "mine" through the two partial indexes of its arms: no Seq Scan, no Sort for the company. Custom plans: the
// reader runs them (JoinTxPgxTenantCustomPlans).
func TestFollowUps_PlansReadTheirIndex(t *testing.T) {
	ctx := t.Context()
	// 6 companies x 10,000 pending reminders: 400 assignees each, 1 in 20 held for a stand-in
	seedReminderCompanies(t, "r", `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at, responsible_membership_id, lead_owner_membership_id)
		SELECT gen_random_uuid(), md5($1::text ||'t' || (g % 6))::uuid, md5($1::text ||'l' || (g % 3000))::uuid, md5($1::text ||'a' || (g % 400))::uuid,
		       'manual', 'pending', now() + (g || ' minutes')::interval, now(),
		       CASE WHEN g % 20 = 0 THEN md5($1::text ||'s' || (g % 40))::uuid END,
		       CASE WHEN (g % 3000) % 10 <> 0 THEN md5($1::text ||'a' || ((g % 3000) % 400))::uuid END
		FROM generate_series(1, 60000) g`)
	var tenantID, mine, owner, lead uuid.UUID

	require.NoError(t, sharedPG.Pool().QueryRow(ctx, `SELECT md5('rt0')::uuid, md5('rs0')::uuid, md5('ra0')::uuid, md5('rl0')::uuid`).Scan(&tenantID, &mine, &owner, &lead))

	named := func(desc bool, over map[string]any) map[string]any {
		out := map[string]any{
			"tenant_id": tenantID, "page_size": 51,
			"cursor_time": pagination.FirstPageTime(desc), "cursor_id": uuid.Nil,
		}
		if desc {
			out["cursor_id"] = uuid.Max
		}
		maps.Copy(out, over)
		return out
	}
	var rows []pgtest.SortGateRow
	for _, st := range []struct {
		name string
		desc bool
	}{{"ListFollowUpsByDueAsc", false}, {"ListFollowUpsByDueDesc", true}} {
		for _, c := range []struct {
			name    string
			over    map[string]any
			indexes []string
			sorts   int
		}{
			{"no filter", nil, []string{"idx_crm_reminders_tenant_pending_due"}, 0},
			{"a type", map[string]any{"types": []string{"manual"}}, []string{"idx_crm_reminders_tenant_pending_due"}, 0},
			// "mine" ships as two seeks, merged by the adapter: the reminders assigned to the member (gated as an owner is, below) and the ones held for them (their assignee has left)
			{"mine held", map[string]any{"mine_held": mine}, []string{"idx_crm_reminders_pending_responsible_due"}, 0},
		} {
			rows = append(rows, pgtest.SortGateRow{
				Name:      st.name + " " + c.name,
				Statement: pgtest.ShippedStatement(t, "sql/crm_follow_ups.sql", st.name),
				Named:     named(st.desc, c.over), Tenant: tenantID.String(), Modes: []pgtest.PlanMode{pgtest.Custom},
				WantIndexes: c.indexes, WantSorts: c.sorts,
				SortBound: "one lead's pending reminders, or one member's own: the planner prices a member at the team's average, a few dozen",
				SortRows:  pgtest.SortRowsCeiling,
			})
		}
	}
	// a caller with a lead scope reads one lead owner at a time on that owner's own partial index, and the pool on its own:
	// the owner of a reminder's lead is projected onto the reminder, so each is one seek in due order (no Sort, no join, the
	// read stops at the page). The pool's seek is gated here; each member's is measured, with the rows and buffers it reads,
	// on a team whose members hold hundreds of reminders each in TestFollowUps_EachArmReadsAPageNotTheCompany (a member the
	// planner prices at a few dozen reminders may read all of them and sort: that is the member's own few, never more).
	for _, st := range []struct {
		name string
		desc bool
	}{{"ListPoolFollowUpsByDueAsc", false}, {"ListPoolFollowUpsByDueDesc", true}} {
		rows = append(rows, pgtest.SortGateRow{
			Name: st.name, Statement: pgtest.ShippedStatement(t, "sql/crm_follow_ups.sql", st.name),
			Named: named(st.desc, nil), Tenant: tenantID.String(), Modes: []pgtest.PlanMode{pgtest.Custom},
			WantIndexes: []string{"idx_crm_reminders_pool_pending_due"},
		})
	}
	pgtest.SortGate(t, sharedPG.Pool(), rows)
	// an owner's reminders: that owner's own index range, however the planner prices the owner (it may read the range and
	// sort it), never the company's
	for _, name := range []string{"ListFollowUpsByDueAsc", "ListFollowUpsByDueDesc"} {
		desc := strings.HasSuffix(name, "Desc")
		row := pgtest.SortGateRow{
			Name: name + " an owner", Statement: pgtest.ShippedStatement(t, "sql/crm_follow_ups.sql", name),
			Named: named(desc, map[string]any{"owner": owner}), Tenant: tenantID.String(), WantIndexes: []string{"idx_crm_reminders_pending_assignee_due"},
		}
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			requireMemberRangeOnly(t, memberRead{"assigned_to_membership_id", row, owner.String()})
		})
	}
	// "mine" (assigned) is the same seek on the same index. A search that found leads is one seek per lead, on that lead's own range
	// of the lead index, however the planner prices the lead (it may read the range and sort it: that lead's own few reminders).
	for _, name := range []string{"ListFollowUpsByDueAsc", "ListFollowUpsByDueDesc"} {
		desc := strings.HasSuffix(name, "Desc")
		for _, c := range []struct {
			name, column, index string
			over                map[string]any
			member              uuid.UUID
		}{
			{"mine, assigned", "assigned_to_membership_id", "idx_crm_reminders_pending_assignee_due", map[string]any{"mine_assigned": mine}, mine},
			{"a lead", "lead_id", "idx_crm_reminders_tenant_lead_due", map[string]any{"lead": lead}, lead},
		} {
			row := pgtest.SortGateRow{
				Name: name + " " + c.name, Statement: pgtest.ShippedStatement(t, "sql/crm_follow_ups.sql", name),
				Named: named(desc, c.over), Tenant: tenantID.String(), WantIndexes: []string{c.index},
			}
			t.Run(row.Name, func(t *testing.T) {
				t.Parallel()
				requireMemberRangeOnly(t, memberRead{c.column, row, c.member.String()})
			})
		}
	}
}

// requireLeadsRangeOnly is the gate of the one read of a search that found many leads (the leads' twin statements): the lead index and nothing
// else, no Seq Scan, at most one Sort, every scan of that index bounded by the company and the named leads (`tenant_id = … AND lead_id = ANY`), so
// whatever it sorts is those leads' own reminders, never the company's. The planner may also walk the lead index per lead in order; both are bounded.
func requireLeadsRangeOnly(t *testing.T, row pgtest.SortGateRow) {
	t.Helper()
	ctx := t.Context()
	args := row.Statement.Args(t, nil, row.Named)
	tx, err := sharedPG.Pool().Begin(ctx)
	require.NoError(t, err)
	rlstest.SetSessionTenant(t, ctx, tx, row.Tenant)
	plan, err := row.Statement.Plan(ctx, tx, args...)
	require.NoError(t, tx.Rollback(ctx))
	require.NoError(t, err)
	require.Equal(t, row.WantIndexes, pgtest.IndexNames(plan), "plan:\n%s", plan)
	sorts := 0
	pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
		switch n.NodeType {
		case "Seq Scan":
			t.Errorf("plan scans the table:\n%s", plan)
		case "Sort", "Incremental Sort":
			sorts++
		}
		if n.IndexName != "" {
			require.Contains(t, n.IndexCond, "tenant_id = '"+row.Tenant+"'", "plan:\n%s", plan)
			require.Contains(t, n.IndexCond, "lead_id = ANY", "the index read is not bounded by the leads:\n%s", plan)
		}
	})
	require.LessOrEqual(t, sorts, 1, "plan:\n%s", plan)
}

// planNode is the part of an EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) node the bound reads.
type planNode struct {
	NodeType   string     `json:"Node Type"`              //nolint:tagliatelle // EXPLAIN names its keys
	IndexName  string     `json:"Index Name"`             //nolint:tagliatelle // EXPLAIN names its keys
	ActualRows float64    `json:"Actual Rows"`            //nolint:tagliatelle // EXPLAIN names its keys
	Loops      float64    `json:"Actual Loops"`           //nolint:tagliatelle // EXPLAIN names its keys
	Removed    float64    `json:"Rows Removed by Filter"` //nolint:tagliatelle // EXPLAIN names its keys
	SharedHit  int64      `json:"Shared Hit Blocks"`      //nolint:tagliatelle // EXPLAIN names its keys
	SharedRead int64      `json:"Shared Read Blocks"`     //nolint:tagliatelle // EXPLAIN names its keys
	ChildPlans []planNode `json:"Plans"`                  //nolint:tagliatelle // EXPLAIN names its keys
}

func (n planNode) walk(visit func(planNode)) {
	visit(n)
	for _, c := range n.ChildPlans {
		c.walk(visit)
	}
}

// analyse runs the shipped statement under the company with EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON), rolled back, and
// returns its root node and the plan's text.
func analyse(t *testing.T, st pgtest.Statement, tenantID uuid.UUID, named map[string]any) (planNode, string) {
	t.Helper()
	ctx := t.Context()
	tx, err := sharedPG.Pool().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	rlstest.SetSessionTenant(t, ctx, tx, tenantID.String())
	var raw []byte
	require.NoError(t, tx.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+st.SQL, st.Args(t, nil, named)...).Scan(&raw))
	var doc []struct {
		Plan planNode `json:"Plan"` //nolint:tagliatelle // EXPLAIN names its keys
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	require.Len(t, doc, 1)
	return doc[0].Plan, string(raw)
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
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('bt0')::uuid`).Scan(&tenantID))
	var members []uuid.UUID
	rowsM, err := owner.Query(ctx, `SELECT DISTINCT assignee_membership_id FROM crm.crm_leads WHERE tenant_id = $1 AND assignee_membership_id IS NOT NULL ORDER BY 1`, tenantID)
	require.NoError(t, err)
	members, err = pgx.CollectRows(rowsM, pgx.RowTo[uuid.UUID])
	require.NoError(t, err)
	require.Len(t, members, 200, "the seed holds a 200-member team")

	const page = 51
	named := func(desc bool, over map[string]any) map[string]any {
		out := map[string]any{"tenant_id": tenantID, "page_size": page, "cursor_time": pagination.FirstPageTime(desc), "cursor_id": uuid.Nil}
		if desc {
			out["cursor_id"] = uuid.Max
		}
		maps.Copy(out, over)
		return out
	}
	// bounded: the arm reads at most the page's rows (the index entries it answers plus the ones a filter removed)
	// and touches a page's buffers (the rows' heap pages and a few index pages), whatever the company holds
	requireAPage := func(t *testing.T, name, wantIndex string, root planNode, text string) {
		t.Helper()
		var read float64
		indexes := map[string]bool{}
		root.walk(func(n planNode) {
			switch n.NodeType {
			case "Seq Scan", "Sort", "Incremental Sort", "Hash Join", "Merge Join", "Hash", "Nested Loop", "Bitmap Heap Scan":
				t.Errorf("%s: the plan has a %s:\n%s", name, n.NodeType, text)
			}
			if n.IndexName != "" {
				indexes[n.IndexName] = true
				read += (n.ActualRows + n.Removed) * n.Loops
			}
		})
		require.Equal(t, map[string]bool{wantIndex: true}, indexes, "%s: the plan reads exactly its own index:\n%s", name, text)
		require.LessOrEqual(t, read, float64(page), "%s: rows read are the page's, not the company's:\n%s", name, text)
		require.LessOrEqual(t, root.SharedHit+root.SharedRead, int64(page+30), "%s: buffers touched are a page's:\n%s", name, text)
		t.Logf("%s: %d rows read, %d buffers", name, int(read), root.SharedHit+root.SharedRead)
	}
	for _, desc := range []bool{false, true} {
		dir := map[bool]string{false: "Asc", true: "Desc"}[desc]
		for _, m := range members { // every member of the team: each unit is one bounded seek
			name := fmt.Sprintf("ListOwnedFollowUpsByDue%s %s", dir, m)
			root, text := analyse(t, pgtest.ShippedStatement(t, "sql/crm_follow_ups.sql", "ListOwnedFollowUpsByDue"+dir), tenantID, named(desc, map[string]any{"lead_owner": m}))
			requireAPage(t, name, "idx_crm_reminders_owner_pending_due", root, text)
		}
		root, text := analyse(t, pgtest.ShippedStatement(t, "sql/crm_follow_ups.sql", "ListPoolFollowUpsByDue"+dir), tenantID, named(desc, nil))
		requireAPage(t, "ListPoolFollowUpsByDue"+dir, "idx_crm_reminders_pool_pending_due", root, text)
	}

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

// AC3b fix wave 3 (N4): a search that found more than adapters.MaxLeadSeeks leads is ONE read over them, never a seek per lead and owner. Both
// sides of the cap are gated: up to the cap each lead is the lead's own range of the lead index (the "a lead" rows of TestFollowUps_PlansReadTheirIndex,
// run once per lead); past it the leads' twin statement reads the lead index by `lead_id = ANY(500 leads)` and sorts only those leads' own reminders,
// the owners named a residual of that read (TestFollowUps_ALeadSearchOfManyLeadsAnswersWhatSeeksPerLeadAnswer) and not a multiplier.
func TestFollowUps_ASearchOfManyLeadsIsOneBoundedRead(t *testing.T) {
	ctx := t.Context()
	seedReminderCompanies(t, "q", `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at, responsible_membership_id, lead_owner_membership_id)
		SELECT gen_random_uuid(), md5($1::text ||'t' || (g % 6))::uuid, md5($1::text ||'l' || (g % 3000))::uuid, md5($1::text ||'a' || (g % 400))::uuid,
		       'manual', 'pending', now() + (g || ' minutes')::interval, now(), NULL, NULL
		FROM generate_series(1, 60000) g`)
	var tenantID uuid.UUID
	require.NoError(t, sharedPG.Pool().QueryRow(ctx, `SELECT md5('qt0')::uuid`).Scan(&tenantID))
	// company 0's leads are those l with l % 6 = 0 (3,000 of them, with 10,000 reminders); a search names 25 or 100 of them, the ones a name or a phone
	// starts: a handful of the company's leads, as a search is (a search that names a sixth of them is a company walk the planner may rightly choose)
	leadsOf := func(n int) []uuid.UUID {
		rows, err := sharedPG.Pool().Query(ctx, `SELECT md5('ql' || (g * 6))::uuid FROM generate_series(0, $1::int - 1) g`, n)
		require.NoError(t, err)
		leads, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		require.NoError(t, err)
		return leads
	}
	for _, c := range []struct {
		name string
		desc bool
		over map[string]any
	}{
		{"ListLeadsFollowUpsByDueAsc", false, map[string]any{"seek_leads": leadsOf(25)}},
		{"ListLeadsFollowUpsByDueDesc", true, map[string]any{"seek_leads": leadsOf(25)}},
		{"ListLeadsFollowUpsByDueAsc", false, map[string]any{"seek_leads": leadsOf(100)}},
		{"ListLeadsFollowUpsByDueDesc", true, map[string]any{"seek_leads": leadsOf(100)}},
	} {
		named := map[string]any{"tenant_id": tenantID, "page_size": 51, "cursor_time": pagination.FirstPageTime(c.desc), "cursor_id": uuid.Nil}
		if c.desc {
			named["cursor_id"] = uuid.Max
		}
		maps.Copy(named, c.over)
		row := pgtest.SortGateRow{
			Name: c.name, Statement: pgtest.ShippedStatement(t, "sql/crm_follow_ups.sql", c.name), Named: named, Tenant: tenantID.String(),
			WantIndexes: []string{"idx_crm_reminders_tenant_lead_due"},
		}
		t.Run(fmt.Sprintf("%s %d leads", row.Name, len(c.over["seek_leads"].([]uuid.UUID))), func(t *testing.T) {
			t.Parallel()
			requireLeadsRangeOnly(t, row)
		})
	}
}
