//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"cmp"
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

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// seedWalkTasks seeds company 0 with 20,000 tasks of 40 assignees, 10 assigners and 200 leads, and company 1 with 600
// tasks of 4 assignees, both beside a long tail of small companies. Times repeat, so every order has ties.
func seedWalkTasks(t *testing.T, seed string) *pgx.Conn {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	seeds := ownerseed.New(owner)
	require.NoError(t, seeds.SetSessionReplicaRole(ctx))
	require.NoError(t, seeds.SeedWalkTasks(ctx, ownerseed.SeedWalkTasksParams{Seed: seed, Company: 0, N: 20000, Assignees: 40, Leads: 200}))
	require.NoError(t, seeds.SeedWalkTasks(ctx, ownerseed.SeedWalkTasksParams{Seed: seed, Company: 1, N: 600, Assignees: 4, Leads: 8}))
	pgtest.SeedTail(t, owner, tail, "tasks.work_items") // and analysed
	return owner
}

func walkID(t *testing.T, owner *pgx.Conn, seed, name string) string {
	t.Helper()
	id, err := ownerseed.New(owner).Md5Uuid(t.Context(), seed+name)
	require.NoError(t, err)
	return id
}

// Every walk statement reads the index of its arm and order under the scan budget, the keyset in the Index Cond.
func TestWorkItemSorts_EveryWalkUsesItsIndex(t *testing.T) {
	t.Parallel()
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
			pgtest.SortGate(t, sharedPG.Pool(t), rows)
		})
	}
}

// Paging every order to the end answers exactly the rows one ordered query over the whole company answers, whichever
// walks the request takes and however often the budget cuts a page short.
func TestWorkItemSorts_PagingAnswersEveryRowOnceInOrder(t *testing.T) {
	t.Parallel()
	const seed = "wkq"
	owner := seedWalkTasks(t, seed)
	ctx := t.Context()
	repo := adapters.NewWorkItemRepository(sharedPG.Pool(t), pg.NewTransactor(sharedPG.Pool(t)))
	large, small := tenancy.ID(pgtest.Company(seed, 0)), tenancy.ID(pgtest.Company(seed, 1))
	a0, a1, a2 := walkID(t, owner, seed, "a0"), walkID(t, owner, seed, "a1"), walkID(t, owner, seed, "a2")
	b1, lead, batch := walkID(t, owner, seed, "b1"), walkID(t, owner, seed, "l3"), walkID(t, owner, seed, "batch")
	largeScope := walkIDs(t, owner, seed, "a", 30)
	from, to := time.Now().UTC().Add(30*time.Minute), time.Now().UTC().Add(100*time.Minute)

	cases := []struct {
		name string
		tid  tenancy.ID
		size int
		f    workitem.ListFilter
		keep func(ownerseed.WorkItemsOfCompanyRow) bool
	}{
		{"company", small, 37, workitem.ListFilter{}, func(ownerseed.WorkItemsOfCompanyRow) bool { return true }},
		{"one assignee", small, 7, workitem.ListFilter{AssignedToMembershipID: a1},
			func(r ownerseed.WorkItemsOfCompanyRow) bool { return r.AssignedTo == a1 }},
		{"assignees", small, 37, workitem.ListFilter{Assignees: []string{a0, a2}},
			func(r ownerseed.WorkItemsOfCompanyRow) bool { return slices.Contains([]string{a0, a2}, r.AssignedTo) }},
		{"nobody", small, 10, workitem.ListFilter{Assignees: []string{}}, func(ownerseed.WorkItemsOfCompanyRow) bool { return false }},
		{"a scope and what the caller assigned", small, 17, workitem.ListFilter{SelfFilter: []string{a0, a1}, AlsoAssignedBy: b1},
			func(r ownerseed.WorkItemsOfCompanyRow) bool {
				return slices.Contains([]string{a0, a1}, r.AssignedTo) || r.AssignedBy == b1
			}},
		{"a scope asked for one outside it", small, 17, workitem.ListFilter{SelfFilter: []string{a0}, AlsoAssignedBy: b1, AssignedToMembershipID: a1},
			func(r ownerseed.WorkItemsOfCompanyRow) bool { return r.AssignedTo == a1 && r.AssignedBy == b1 }},
		{"a lead", small, 9, workitem.ListFilter{LeadID: lead}, func(r ownerseed.WorkItemsOfCompanyRow) bool { return r.LeadID == lead }},
		{"state type priority", small, 11, workitem.ListFilter{
			States: []workitem.State{workitem.StatePending}, Types: []workitem.Type{workitem.TypeFollowUp},
			Priorities: []workitem.Priority{workitem.PriorityUrgent, workitem.PriorityMedium},
		}, func(r ownerseed.WorkItemsOfCompanyRow) bool {
			return r.State == "pending" && r.Type == "follow_up" && (r.Priority == "urgent" || r.Priority == "medium")
		}},
		{"a range of due", small, 13, workitem.ListFilter{DueFrom: from, DueTo: to},
			func(r ownerseed.WorkItemsOfCompanyRow) bool {
				return !r.DueAt.Time.Before(from) && r.DueAt.Time.Before(to)
			}},
		{"a few rows of a large company", large, 25, workitem.ListFilter{BatchID: batch}, func(r ownerseed.WorkItemsOfCompanyRow) bool { return r.BatchID == batch }},
		{"a large scope reads the company", large, 50, workitem.ListFilter{
			SelfFilter: largeScope, BatchID: batch,
		}, func(r ownerseed.WorkItemsOfCompanyRow) bool {
			return r.BatchID == batch && slices.Contains(largeScope, r.AssignedTo)
		}},
	}
	orders := []struct {
		key  string
		cmp  func(a, b ownerseed.WorkItemsOfCompanyRow) int
		kind pagination.ValueKind
	}{
		{"due:asc", func(a, b ownerseed.WorkItemsOfCompanyRow) int {
			return cmp.Or(a.DueAt.Time.Compare(b.DueAt.Time), strings.Compare(a.ID, b.ID))
		}, pagination.ValueTime},
		{"created:desc", func(a, b ownerseed.WorkItemsOfCompanyRow) int {
			return cmp.Or(b.CreatedAt.Time.Compare(a.CreatedAt.Time), strings.Compare(b.ID, a.ID))
		}, pagination.ValueTime},
		{"priority:desc", func(a, b ownerseed.WorkItemsOfCompanyRow) int {
			return cmp.Or(cmp.Compare(b.PriorityRank, a.PriorityRank), b.DueAt.Time.Compare(a.DueAt.Time), strings.Compare(b.ID, a.ID))
		}, pagination.ValueTimeNum},
	}
	for _, c := range cases {
		for _, o := range orders {
			t.Run(c.name+" by "+o.key, func(t *testing.T) { // arch-test:serial — shares one seeded company
				all, err := ownerseed.New(owner).WorkItemsOfCompany(ctx, c.tid.String())
				require.NoError(t, err)
				kept := slices.DeleteFunc(all, func(r ownerseed.WorkItemsOfCompanyRow) bool { return !c.keep(r) })
				slices.SortFunc(kept, o.cmp)
				want := make([]string, 0, len(kept))
				for _, r := range kept {
					want = append(want, r.ID)
				}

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
	ids := make([]string, 0, n)
	for g := range n {
		id, err := ownerseed.New(owner).Md5Uuid(t.Context(), fmt.Sprint(seed, prefix, g))
		require.NoError(t, err)
		ids = append(ids, id)
	}
	return ids
}
