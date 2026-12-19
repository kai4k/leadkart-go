//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds tens of thousands of tasks in one statement as the schema owner, reads the plans of
// the SHIPPED statement text and compares the repository's pages with one ordered query over the whole company.

package adapters_test

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// seedWalkTasks seeds company 0 with 20,000 tasks of 40 assignees, 10 assigners and 200 leads, and company 1 with 600
// tasks of 4 assignees, both beside a long tail of small companies. Times repeat, so every order has ties.
func seedWalkTasks(t *testing.T, seed string) *pgx.Conn {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "tasks.work_items", Where: "tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 4) g)",
		Args: []any{seed}}, tail.Rows("tasks.work_items"))
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	const insert = `INSERT INTO tasks.work_items
		(id, tenant_id, type, priority, state, title, assigned_to_membership_id, assigned_by_membership_id, due_at, created_at,
		 created_by_membership_id, lead_id, batch_id)
		SELECT md5($1::text || 'w' || $2::int || '-' || g)::uuid, md5($1::text || $2::int)::uuid,
		       CASE WHEN g % 3 = 0 THEN 'manual' ELSE 'follow_up' END,
		       (ARRAY['low','medium','high','urgent'])[1 + g % 4],
		       CASE WHEN g % 10 = 0 THEN 'pending' ELSE 'completed' END, 'Call',
		       md5($1::text || 'a' || (g % $4::int))::uuid, md5($1::text || 'b' || (g % 10))::uuid,
		       date_trunc('minute', now()) + ((g / 3) || ' minutes')::interval,
		       date_trunc('minute', now()) - ((g / 5) || ' minutes')::interval,
		       md5($1::text || 'b' || (g % 10))::uuid, md5($1::text || 'l' || (g % $5::int))::uuid,
		       CASE WHEN g % 97 = 0 THEN md5($1::text || 'batch')::uuid END
		FROM generate_series(1, $3::int) g`
	_, err = owner.Exec(ctx, insert, seed, 0, 20000, 40, 200)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, insert, seed, 1, 600, 4, 8)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "tasks.work_items") // and analysed
	return owner
}

func walkID(t *testing.T, owner *pgx.Conn, seed, name string) string {
	t.Helper()
	var id string
	require.NoError(t, owner.QueryRow(t.Context(), `SELECT md5($1::text || $2::text)::uuid::text`, seed, name).Scan(&id))
	return id
}

// Every walk statement reads the index of its arm and order under the scan budget, the keyset in the Index Cond.
func TestWorkItemSorts_EveryWalkUsesItsIndex(t *testing.T) {
	const seed = "wkp"
	owner := seedWalkTasks(t, seed)
	tid := pgtest.Company(seed, 0)
	member, assigner, lead := walkID(t, owner, seed, "a3"), walkID(t, owner, seed, "b3"), walkID(t, owner, seed, "l3")
	const page = 51
	now := time.Now().UTC()

	for _, arm := range []struct {
		name, id string
		indexes  [3]string // due, created, priority
	}{
		{"Company", "", [3]string{"idx_tasks_tenant_due_id", "idx_tasks_work_items_tenant_created", "idx_tasks_work_items_tenant_priority"}},
		{"Assignee", member, [3]string{"idx_tasks_work_items_tenant_assignee_due", "idx_tasks_work_items_tenant_assignee_created", "idx_tasks_work_items_tenant_assignee_priority"}},
		{"Assigner", assigner, [3]string{"idx_tasks_work_items_tenant_assigner_due", "idx_tasks_work_items_tenant_assigner_created", "idx_tasks_work_items_tenant_assigner_priority"}},
		{"Lead", lead, [3]string{"idx_tasks_work_items_tenant_lead_due", "idx_tasks_work_items_tenant_lead_created", "idx_tasks_work_items_tenant_lead_priority"}},
	} {
		t.Run(arm.name, func(t *testing.T) { // arch-test:serial — shares one seeded company
			var rows []pgtest.SortGateRow
			for i, order := range []struct {
				name, keyset string
				first        map[string]any
				later        map[string]any
			}{
				{"Due", "ROW(due_at, id) >",
					map[string]any{"cursor_at": pagination.FirstPageTime(false), "cursor_id": pagination.FirstPageIDAsc},
					map[string]any{"cursor_at": now.Add(24 * time.Hour), "cursor_id": uuid.NewString()}},
				{"Created", "ROW(created_at, id) <",
					map[string]any{"cursor_at": pagination.FirstPageTime(true), "cursor_id": pagination.FirstPageID},
					map[string]any{"cursor_at": now.Add(-time.Hour), "cursor_id": uuid.NewString()}},
				{"Priority", "ROW(priority_rank, due_at, id) <",
					map[string]any{"cursor_rank": pagination.FirstPageNum(true), "cursor_at": pagination.FirstPageTime(true), "cursor_id": pagination.FirstPageID},
					map[string]any{"cursor_rank": int64(4), "cursor_at": now.Add(24 * time.Hour), "cursor_id": uuid.NewString()}},
			} {
				index, keyset := arm.indexes[i], order.keyset
				// The repository reads with custom plans. A generic plan estimates one row per assigner or customer (most companies
				// are tiny) and takes the older two-column index of those, so only the other two arms are gated under both.
				modes := []pgtest.PlanMode{pgtest.Custom}
				if arm.name == "Company" || arm.name == "Assignee" {
					modes = append(modes, pgtest.Generic)
				}
				add := func(name string, atLeast int, cursor, set map[string]any) {
					named := map[string]any{"walk_tenant": tid, "states": []string{}, "types": []string{}, "priorities": []string{},
						"assignees": []string{}, "restricted": false, "scope_members": []string{}, "also_by": nil, "batch_id": nil,
						"skip_members": []string{}, "from_at": nil, "to_at": nil, "scan_budget": pagination.ScanBudget,
						"page_size": page, "has_residual": false}
					if arm.id != "" {
						named["arm_id"] = arm.id
					}
					maps.Copy(named, cursor)
					maps.Copy(named, set)
					row := pgtest.SortGateRow{Name: order.name + "/" + name,
						Statement: pgtest.ShippedStatement(t, "sql/work_items.sql", "Walk"+arm.name+"WorkItemsBy"+order.name+"Batch"),
						Named:     named, Tenant: tid, Modes: modes, WantIndexes: []string{index},
						ScanBudget: pagination.ScanBudget, StepsColumn: "scanned", PageReads: page, ScanAtLeast: atLeast,
						PlanChecks: []func(testing.TB, pgtest.PlanMode, string){func(t testing.TB, _ pgtest.PlanMode, plan string) {
							t.Helper()
							found := false
							pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
								found = found || (n.IndexName == index && strings.Contains(n.IndexCond, keyset))
							})
							if !found {
								t.Errorf("%q is in no Index Cond of %s:\n%s", keyset, index, plan)
							}
						}}}
					if atLeast == 0 {
						row.MinMatched = 1
					}
					if atLeast > 0 || set["has_residual"] == true {
						row.PageReads = 0 // a residual reads past the rows it drops
					}
					rows = append(rows, row)
				}
				add("first page", 0, order.first, nil)
				add("a later page", 0, order.later, nil)
				add("filters", 0, order.first, map[string]any{"states": []string{"pending", "completed"}, "types": []string{"follow_up"},
					"priorities": []string{"urgent", "high", "medium", "low"}, "has_residual": true})
				add("nothing matches", min(pagination.ScanBudget, map[string]int{"Company": 20000, "Assignee": 500, "Assigner": 2000, "Lead": 100}[arm.name]),
					order.first, map[string]any{"states": []string{"cancelled"}, "has_residual": true})
			}
			pgtest.SortGate(t, sharedPG.Pool(), rows)
		})
	}
}

// Paging every order to the end answers exactly the rows one ordered query over the whole company answers, whichever
// walks the request takes and however often the budget cuts a page short.
func TestWorkItemSorts_PagingAnswersEveryRowOnceInOrder(t *testing.T) {
	const seed = "wkq"
	owner := seedWalkTasks(t, seed)
	ctx := t.Context()
	repo := adapters.NewWorkItemRepository(sharedPG.Pool(), pg.NewTransactor(sharedPG.Pool()))
	large, small := tenant.ID(pgtest.Company(seed, 0)), tenant.ID(pgtest.Company(seed, 1))
	a0, a1, a2 := walkID(t, owner, seed, "a0"), walkID(t, owner, seed, "a1"), walkID(t, owner, seed, "a2")
	b1, lead, batch := walkID(t, owner, seed, "b1"), walkID(t, owner, seed, "l3"), walkID(t, owner, seed, "batch")
	from, to := time.Now().UTC().Add(30*time.Minute), time.Now().UTC().Add(100*time.Minute)

	cases := []struct {
		name  string
		tid   tenant.ID
		size  int
		f     workitem.ListFilter
		where string
		args  []any
	}{
		{"company", small, 37, workitem.ListFilter{}, "true", nil},
		{"one assignee", small, 7, workitem.ListFilter{AssignedToMembershipID: a1},
			"assigned_to_membership_id = $2", []any{a1}},
		{"assignees", small, 37, workitem.ListFilter{Assignees: []string{a0, a2}},
			"assigned_to_membership_id = ANY($2::uuid[])", []any{[]string{a0, a2}}},
		{"nobody", small, 10, workitem.ListFilter{Assignees: []string{}}, "false", nil},
		{"a scope and what the caller assigned", small, 17, workitem.ListFilter{SelfFilter: []string{a0, a1}, AlsoAssignedBy: b1},
			"(assigned_to_membership_id = ANY($2::uuid[]) OR assigned_by_membership_id = $3)", []any{[]string{a0, a1}, b1}},
		{"a scope asked for one outside it", small, 17, workitem.ListFilter{SelfFilter: []string{a0}, AlsoAssignedBy: b1, AssignedToMembershipID: a1},
			"assigned_to_membership_id = $2 AND assigned_by_membership_id = $3", []any{a1, b1}},
		{"a lead", small, 9, workitem.ListFilter{LeadID: lead}, "lead_id = $2", []any{lead}},
		{"state type priority", small, 11, workitem.ListFilter{
			States: []workitem.State{workitem.StatePending}, Types: []workitem.Type{workitem.TypeFollowUp},
			Priorities: []workitem.Priority{workitem.PriorityUrgent, workitem.PriorityMedium},
		}, "state = 'pending' AND type = 'follow_up' AND priority IN ('urgent', 'medium')", nil},
		{"a range of due", small, 13, workitem.ListFilter{DueFrom: from, DueTo: to},
			"due_at >= $2 AND due_at < $3", []any{from, to}},
		{"a few rows of a large company", large, 25, workitem.ListFilter{BatchID: batch}, "batch_id = $2", []any{batch}},
		{"a large scope reads the company", large, 50, workitem.ListFilter{
			SelfFilter: walkIDs(t, owner, seed, "a", 30), BatchID: batch,
		}, "batch_id = $2 AND assigned_to_membership_id = ANY($3::uuid[])", []any{batch, walkIDs(t, owner, seed, "a", 30)}},
	}
	orders := []struct {
		key, by string
		kind    pagination.ValueKind
	}{
		{"due:asc", "due_at, id", pagination.ValueTime},
		{"created:desc", "created_at DESC, id DESC", pagination.ValueTime},
		{"priority:desc", "priority_rank DESC, due_at DESC, id DESC", pagination.ValueTimeNum},
	}
	for _, c := range cases {
		for _, o := range orders {
			t.Run(c.name+" by "+o.key, func(t *testing.T) { // arch-test:serial — shares one seeded company
				rows, err := owner.Query(ctx, "SELECT id::text FROM tasks.work_items WHERE tenant_id = $1 AND NOT is_deleted AND "+
					c.where+" ORDER BY "+o.by, append([]any{c.tid.String()}, c.args...)...)
				require.NoError(t, err)
				want, err := pgx.CollectRows(rows, pgx.RowTo[string])
				require.NoError(t, err)

				filter := c.f
				filter.Order = o.key
				got := []string{}
				cursor := pagination.Cursor{}
				for pages := 0; ; pages++ {
					require.Less(t, pages, 200, "paging does not end")
					page, err := repo.ListPage(ctx, c.tid, filter, cursor, c.size)
					require.NoError(t, err)
					for _, w := range page.Items {
						got = append(got, w.ID().String())
					}
					if !page.HasMore {
						break
					}
					cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListTasksWorkItems, c.tid), o.key, o.kind)
					require.NoError(t, err)
				}
				require.Equal(t, want, got)
			})
		}
	}
}

func walkIDs(t *testing.T, owner *pgx.Conn, seed, prefix string, n int) []string {
	t.Helper()
	rows, err := owner.Query(t.Context(), `SELECT md5($1::text || $2::text || g)::uuid::text FROM generate_series(0, $3::int - 1) g`, seed, prefix, n)
	require.NoError(t, err)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return ids
}
