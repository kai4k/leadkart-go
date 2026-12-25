// work_item_walk_pg.go reads the sorted task list (LIST SCAN BUDGET): a walk of the sort's own index
// for the narrowest set the request names, every other filter and the caller's scope a residual.
//
//   - a customer (lead_id): that customer's walk;
//   - named assignees, or a restricted scope: one walk per member (and, for a scope, one of what the
//     caller assigned to others), merged by [pagination.MergeWalks];
//   - the company, or more walks than [pagination.PathOfWalks] allows: the company's walk.
package adapters

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters/db"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// The sorts of the list, as ListFilter.Order and the cursor name them.
const (
	orderByDue      = "due:asc"
	orderByCreated  = "created:desc"
	orderByPriority = "priority:desc"
)

type walkArm int

const (
	armCompany walkArm = iota
	armAssignee
	armAssigner
	armLead
)

// walkArgs is one walk's arguments, whichever statement runs it.
type walkArgs = db.WalkAssigneeWorkItemsByPriorityBatchParams

// walkHit is the row every walk statement answers.
type walkHit = db.WalkCompanyWorkItemsByDueBatchRow

// walkCall is one walk to run.
type walkCall struct {
	arm  walkArm
	args walkArgs
}

func (r *WorkItemRepository) listSorted(
	ctx context.Context, tenantID tenancy.ID, f workitem.ListFilter, cursor pagination.Cursor, pageSize int,
) (pagination.Page[*workitem.WorkItem], error) {
	var none pagination.Page[*workitem.WorkItem]
	switch f.Order {
	case orderByDue, orderByCreated, orderByPriority:
	default:
		return none, fmt.Errorf("tasks repo: unknown order %q", f.Order)
	}
	base, empty, err := walkBase(tenantID, f, cursor)
	if err != nil {
		return none, fmt.Errorf("tasks repo: %w", err)
	}
	binding := pagination.BindTenant(pagination.ListTasksWorkItems, tenantID)
	if empty {
		return pagination.BuildWalkPage([]*workitem.WorkItem{}, pageSize, nil, binding, func(*workitem.WorkItem) pagination.Cursor { return pagination.Cursor{} })
	}
	limit := pageSize + 1
	calls, budget, err := planWalks(f, base, limit)
	if err != nil {
		return none, fmt.Errorf("tasks repo: %w", err)
	}

	var walked [][]walkHit
	// Custom plans, so a walk takes its own index whatever the company's size; one snapshot, so a task that moves
	// between two walks of a page is neither shown twice nor missed.
	err = r.tx.JoinTxPgxTenantSnapshot(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		var qerr error
		walked, qerr = runWalks(ctx, r.q.WithTx(tx), f.Order, calls)
		return qerr
	})
	if err != nil {
		return none, fmt.Errorf("tasks repo: list: %w", err)
	}

	outcomes := make([]pagination.WalkOutcome[walkHit], len(walked))
	for i, rows := range walked {
		steps := make([]pagination.WalkRow[walkHit], len(rows))
		for j, row := range rows {
			steps[j] = pagination.WalkRow[walkHit]{Key: row, Matched: row.Matched, IsLast: row.IsLast, Scanned: row.Scanned, N: row.N}
		}
		outcomes[i].Keys, outcomes[i].Stop = pagination.ResolveWalk(steps, limit, budget)
	}
	hits, horizon := pagination.MergeWalks(outcomes, compareHits(f.Order), limit)

	items := make([]*workitem.WorkItem, 0, len(hits))
	cursors := make(map[*workitem.WorkItem]pagination.Cursor, len(hits))
	for _, hit := range hits {
		item, herr := hitToWorkItem(hit)
		if herr != nil {
			return none, herr
		}
		items = append(items, item)
		cursors[item] = hitCursor(f.Order, hit)
	}
	var resume *pagination.Cursor
	if horizon != nil {
		at := hitCursor(f.Order, *horizon)
		resume = &at
	}
	return pagination.BuildWalkPage(items, pageSize, resume, binding, func(w *workitem.WorkItem) pagination.Cursor { return cursors[w] })
}

// walkBase is the arguments every walk of this request shares; empty reports a filter nothing can match.
func walkBase(tenantID tenancy.ID, f workitem.ListFilter, cursor pagination.Cursor) (walkArgs, bool, error) {
	var a walkArgs
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return a, false, err
	}
	a.WalkTenant = tid
	a.ScanBudget = pagination.ScanBudget

	states := stringsOf(f.States, f.State)
	if f.OpenOnly {
		open := []string{workitem.StatePending.String(), workitem.StateInProgress.String(), workitem.StateInReview.String(), workitem.StateOverdue.String()}
		if len(states) > 0 {
			open = slices.DeleteFunc(open, func(s string) bool { return !slices.Contains(states, s) })
		}
		if len(open) == 0 {
			return a, true, nil
		}
		states = open
	}
	a.States, a.Types, a.Priorities = states, stringsOf(f.Types, f.Type), stringsOf(f.Priorities, f.Priority)

	requested := f.Assignees
	if one := f.AssignedToMembershipID; one != "" {
		if requested != nil && !slices.Contains(requested, one) {
			return a, true, nil
		}
		requested = []string{one}
	}
	if requested != nil && len(requested) == 0 {
		return a, true, nil
	}
	a.Assignees = uuidArray(requested)
	a.Restricted = f.SelfFilter != nil
	a.ScopeMembers = uuidArray(f.SelfFilter)
	a.AlsoBy = pgUUIDOpt(f.AlsoAssignedBy)
	a.BatchID = pgUUIDOpt(f.BatchID)
	a.Reviewer = pgUUIDOpt(f.Reviewer)
	a.SkipMembers = []pgtype.UUID{}

	// DueAfter is exclusive and the walk's lower bound inclusive: an instant is stored to the microsecond.
	from := f.DueFrom
	if !f.DueAfter.IsZero() && f.DueAfter.Add(time.Microsecond).After(from) {
		from = f.DueAfter.Add(time.Microsecond)
	}
	to := f.DueTo
	if !f.DueBefore.IsZero() && (to.IsZero() || f.DueBefore.Before(to)) {
		to = f.DueBefore
	}
	a.FromAt, a.ToAt = pgconv.PgTimestamp(from), pgconv.PgTimestamp(to)

	desc := f.Order != orderByDue
	at, id := cursor.SortValue, cursor.ID
	rank := pagination.FirstPageNum(desc)
	if id == "" {
		at, id = pagination.FirstPageTime(desc), pagination.FirstPageIDAsc
		if desc {
			id = pagination.FirstPageID
		}
	} else if cursor.Num != nil {
		rank = *cursor.Num
	}
	a.CursorRank = rank
	a.CursorAt = pgconv.PgRequiredTimestamp(at)
	a.CursorID, err = pgconv.ParseUUID("cursor id", id)
	return a, false, err
}

// mayDropRows is whether a residual filter may drop a row of a walk.
func mayDropRows(f workitem.ListFilter, base walkArgs) bool {
	return len(base.States)+len(base.Types)+len(base.Priorities) > 0 || base.BatchID.Valid || base.Reviewer.Valid ||
		(f.Order != orderByDue && (base.FromAt.Valid || base.ToAt.Valid))
}

// planWalks picks the walks of the request and the budget each one gets.
func planWalks(f workitem.ListFilter, base walkArgs, limit int) ([]walkCall, int, error) {
	// A residual that may drop a row makes the walk step past it: without saying so it would stop early
	// and look finished. The scope and the assignee set never drop a row of a member's own walk.
	filtered := mayDropRows(f, base)
	narrowed := filtered || base.Restricted || len(base.Assignees) > 0
	if f.LeadID != "" {
		c, err := newWalk(base, armLead, f.LeadID, narrowed, limit)
		return []walkCall{c}, pagination.ScanBudget, err
	}
	company := func() ([]walkCall, int, error) {
		c, err := newWalk(base, armCompany, "", narrowed, limit)
		return []walkCall{c}, pagination.ScanBudget, err
	}
	members, assigner := walkMembers(f, base)
	if members == nil {
		return company()
	}
	arms := len(members)
	if assigner != "" {
		arms++
	}
	outside := base.Restricted && slices.ContainsFunc(members, func(m string) bool { return !slices.Contains(f.SelfFilter, m) })
	path := pagination.PathOfWalks(arms, filtered || outside || assigner != "", limit, pagination.ScanBudget)
	if path == pagination.WalkCompany {
		return company()
	}
	budget := pagination.WalkBudget(path, arms, pagination.ScanBudget)
	calls := make([]walkCall, 0, arms)
	for _, m := range members {
		c, err := newWalk(base, armAssignee, m, filtered || outside, limit)
		if err != nil {
			return nil, 0, err
		}
		calls = append(calls, c)
	}
	if assigner != "" {
		// what the caller assigned to someone whose own walk is not running
		c, err := newWalk(base, armAssigner, assigner, true, limit)
		if err != nil {
			return nil, 0, err
		}
		c.args.SkipMembers = uuidArray(members)
		calls = append(calls, c)
	}
	for i := range calls {
		calls[i].args.ScanBudget = int32(budget) //nolint:gosec // at most ScanBudget
	}
	return calls, budget, nil
}

// walkMembers is whose walks answer the request: the named assignees, else a restricted caller's scope
// with what they assigned to others; no members means the company.
func walkMembers(f workitem.ListFilter, base walkArgs) (members []string, assigner string) {
	switch {
	case len(base.Assignees) > 0:
		for _, id := range base.Assignees {
			members = append(members, uuid.UUID(id.Bytes).String())
		}
	case base.Restricted:
		return slices.Compact(slices.Sorted(slices.Values(f.SelfFilter))), f.AlsoAssignedBy
	}
	return members, ""
}

// newWalk is one arm's walk; id names the member or customer it walks, none for the company.
func newWalk(base walkArgs, arm walkArm, id string, residual bool, limit int) (walkCall, error) {
	c := walkCall{arm: arm, args: base}
	c.args.HasResidual = residual
	c.args.PageSize = int32(limit) //nolint:gosec // clamped page size plus one
	if id == "" {
		return c, nil
	}
	parsed, err := pgconv.ParseUUID("walk id", id)
	c.args.ArmID = parsed
	return c, err
}

// runWalks sends the walks, one batch per kind of arm, and answers each walk's rows.
func runWalks(ctx context.Context, q *db.Queries, order string, calls []walkCall) ([][]walkHit, error) {
	out := make([][]walkHit, 0, len(calls))
	for _, arm := range []walkArm{armCompany, armAssignee, armAssigner, armLead} {
		var args []walkArgs
		for _, c := range calls {
			if c.arm == arm {
				args = append(args, c.args)
			}
		}
		if len(args) == 0 {
			continue
		}
		got, err := runArm(ctx, q, arm, order, args)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}

// runArm runs one arm's statement of the order for every argument set.
func runArm(ctx context.Context, q *db.Queries, arm walkArm, order string, args []walkArgs) ([][]walkHit, error) {
	switch order {
	case orderByPriority:
		return runPriority(ctx, q, arm, args)
	case orderByCreated:
		return runCreated(ctx, q, arm, args)
	}
	return runDue(ctx, q, arm, args)
}

func runPriority(ctx context.Context, q *db.Queries, arm walkArm, args []walkArgs) ([][]walkHit, error) {
	switch arm {
	case armAssignee:
		return collect(q.WalkAssigneeWorkItemsByPriorityBatch(ctx, args), func(r db.WalkAssigneeWorkItemsByPriorityBatchRow) walkHit { return walkHit(r) })
	case armAssigner:
		ps := mapArgs(args, func(a walkArgs) db.WalkAssignerWorkItemsByPriorityBatchParams {
			return db.WalkAssignerWorkItemsByPriorityBatchParams(a)
		})
		return collect(q.WalkAssignerWorkItemsByPriorityBatch(ctx, ps), func(r db.WalkAssignerWorkItemsByPriorityBatchRow) walkHit { return walkHit(r) })
	case armLead:
		ps := mapArgs(args, func(a walkArgs) db.WalkLeadWorkItemsByPriorityBatchParams {
			return db.WalkLeadWorkItemsByPriorityBatchParams(a)
		})
		return collect(q.WalkLeadWorkItemsByPriorityBatch(ctx, ps), func(r db.WalkLeadWorkItemsByPriorityBatchRow) walkHit { return walkHit(r) })
	default:
		ps := mapArgs(args, func(a walkArgs) db.WalkCompanyWorkItemsByPriorityBatchParams {
			return db.WalkCompanyWorkItemsByPriorityBatchParams{
				ScanBudget: a.ScanBudget, CursorRank: a.CursorRank, CursorAt: a.CursorAt, CursorID: a.CursorID, States: a.States,
				Types: a.Types, Priorities: a.Priorities, Assignees: a.Assignees, Restricted: a.Restricted, ScopeMembers: a.ScopeMembers,
				AlsoBy: a.AlsoBy, BatchID: a.BatchID, SkipMembers: a.SkipMembers, FromAt: a.FromAt, ToAt: a.ToAt,
				WalkTenant: a.WalkTenant, HasResidual: a.HasResidual, PageSize: a.PageSize,
			}
		})
		return collect(q.WalkCompanyWorkItemsByPriorityBatch(ctx, ps), func(r db.WalkCompanyWorkItemsByPriorityBatchRow) walkHit { return walkHit(r) })
	}
}

// timeArgs drops the rank of a priority walk's arguments: what the walks ordered by one time take.
func timeArgs(a walkArgs) db.WalkAssigneeWorkItemsByDueBatchParams {
	return db.WalkAssigneeWorkItemsByDueBatchParams{
		ScanBudget: a.ScanBudget, CursorAt: a.CursorAt, CursorID: a.CursorID, States: a.States, Types: a.Types,
		Priorities: a.Priorities, Assignees: a.Assignees, Restricted: a.Restricted, ScopeMembers: a.ScopeMembers, AlsoBy: a.AlsoBy,
		BatchID: a.BatchID, SkipMembers: a.SkipMembers, FromAt: a.FromAt, ToAt: a.ToAt, WalkTenant: a.WalkTenant, ArmID: a.ArmID,
		HasResidual: a.HasResidual, PageSize: a.PageSize,
	}
}

// companyTimeArgs is timeArgs without the arm: the company's walk has none.
func companyTimeArgs(a walkArgs) db.WalkCompanyWorkItemsByDueBatchParams {
	return db.WalkCompanyWorkItemsByDueBatchParams{
		ScanBudget: a.ScanBudget, CursorAt: a.CursorAt, CursorID: a.CursorID, States: a.States, Types: a.Types,
		Priorities: a.Priorities, Assignees: a.Assignees, Restricted: a.Restricted, ScopeMembers: a.ScopeMembers, AlsoBy: a.AlsoBy,
		BatchID: a.BatchID, SkipMembers: a.SkipMembers, FromAt: a.FromAt, ToAt: a.ToAt, WalkTenant: a.WalkTenant,
		HasResidual: a.HasResidual, PageSize: a.PageSize,
	}
}

func runDue(ctx context.Context, q *db.Queries, arm walkArm, args []walkArgs) ([][]walkHit, error) {
	switch arm {
	case armAssignee:
		return collect(q.WalkAssigneeWorkItemsByDueBatch(ctx, mapArgs(args, timeArgs)),
			func(r db.WalkAssigneeWorkItemsByDueBatchRow) walkHit { return walkHit(r) })
	case armAssigner:
		ps := mapArgs(args, func(a walkArgs) db.WalkAssignerWorkItemsByDueBatchParams {
			return db.WalkAssignerWorkItemsByDueBatchParams(timeArgs(a))
		})
		return collect(q.WalkAssignerWorkItemsByDueBatch(ctx, ps), func(r db.WalkAssignerWorkItemsByDueBatchRow) walkHit { return walkHit(r) })
	case armLead:
		ps := mapArgs(args, func(a walkArgs) db.WalkLeadWorkItemsByDueBatchParams {
			return db.WalkLeadWorkItemsByDueBatchParams(timeArgs(a))
		})
		return collect(q.WalkLeadWorkItemsByDueBatch(ctx, ps), func(r db.WalkLeadWorkItemsByDueBatchRow) walkHit { return walkHit(r) })
	default:
		return collect(q.WalkCompanyWorkItemsByDueBatch(ctx, mapArgs(args, companyTimeArgs)),
			func(r db.WalkCompanyWorkItemsByDueBatchRow) walkHit { return r })
	}
}

func runCreated(ctx context.Context, q *db.Queries, arm walkArm, args []walkArgs) ([][]walkHit, error) {
	switch arm {
	case armAssignee:
		ps := mapArgs(args, func(a walkArgs) db.WalkAssigneeWorkItemsByCreatedBatchParams {
			return db.WalkAssigneeWorkItemsByCreatedBatchParams(timeArgs(a))
		})
		return collect(q.WalkAssigneeWorkItemsByCreatedBatch(ctx, ps), func(r db.WalkAssigneeWorkItemsByCreatedBatchRow) walkHit { return walkHit(r) })
	case armAssigner:
		ps := mapArgs(args, func(a walkArgs) db.WalkAssignerWorkItemsByCreatedBatchParams {
			return db.WalkAssignerWorkItemsByCreatedBatchParams(timeArgs(a))
		})
		return collect(q.WalkAssignerWorkItemsByCreatedBatch(ctx, ps), func(r db.WalkAssignerWorkItemsByCreatedBatchRow) walkHit { return walkHit(r) })
	case armLead:
		ps := mapArgs(args, func(a walkArgs) db.WalkLeadWorkItemsByCreatedBatchParams {
			return db.WalkLeadWorkItemsByCreatedBatchParams(timeArgs(a))
		})
		return collect(q.WalkLeadWorkItemsByCreatedBatch(ctx, ps), func(r db.WalkLeadWorkItemsByCreatedBatchRow) walkHit { return walkHit(r) })
	default:
		ps := mapArgs(args, func(a walkArgs) db.WalkCompanyWorkItemsByCreatedBatchParams {
			return db.WalkCompanyWorkItemsByCreatedBatchParams(companyTimeArgs(a))
		})
		return collect(q.WalkCompanyWorkItemsByCreatedBatch(ctx, ps), func(r db.WalkCompanyWorkItemsByCreatedBatchRow) walkHit { return walkHit(r) })
	}
}

func mapArgs[T any](args []walkArgs, to func(walkArgs) T) []T { // arch-test:bare-any-generic — converts to each statement's own params type.
	out := make([]T, len(args))
	for i, a := range args {
		out[i] = to(a)
	}
	return out
}

// collect reads a batch's results in order.
func collect[R any](results interface{ Query(func(int, []R, error)) }, to func(R) walkHit) ([][]walkHit, error) { // arch-test:bare-any-generic — each statement has its own row type.
	var out [][]walkHit
	var first error
	results.Query(func(_ int, rows []R, err error) {
		if err != nil {
			if first == nil {
				first = err
			}
			return
		}
		hits := make([]walkHit, len(rows))
		for i, row := range rows {
			hits[i] = to(row)
		}
		out = append(out, hits)
	})
	return out, first
}

// compareHits orders two rows as the sort does.
func compareHits(order string) func(a, b walkHit) int {
	id := func(a, b walkHit) int { return slices.Compare(a.ID.Bytes[:], b.ID.Bytes[:]) }
	switch order {
	case orderByPriority:
		return func(a, b walkHit) int {
			return cmp.Or(cmp.Compare(b.PriorityRank, a.PriorityRank), b.DueAt.Time.Compare(a.DueAt.Time), id(b, a))
		}
	case orderByCreated:
		return func(a, b walkHit) int { return cmp.Or(b.CreatedAt.Time.Compare(a.CreatedAt.Time), id(b, a)) }
	}
	return func(a, b walkHit) int { return cmp.Or(a.DueAt.Time.Compare(b.DueAt.Time), id(a, b)) }
}

func hitCursor(order string, h walkHit) pagination.Cursor {
	c := pagination.Cursor{Key: order, ID: uuid.UUID(h.ID.Bytes).String(), SortValue: h.DueAt.Time.UTC()}
	switch order {
	case orderByCreated:
		c.SortValue = h.CreatedAt.Time.UTC()
	case orderByPriority:
		c.Num = &h.PriorityRank
	}
	return c
}

func hitToWorkItem(h walkHit) (*workitem.WorkItem, error) {
	return listRowToWorkItem(db.ListWorkItemsPageRow{
		ID: h.ID, TenantID: h.TenantID, Type: h.Type, Priority: h.Priority, State: h.State, Title: h.Title, Description: h.Description,
		AssignedToMembershipID: h.AssignedToMembershipID, AssignedByMembershipID: h.AssignedByMembershipID, DueAt: h.DueAt,
		CompletedAt: h.CompletedAt, CancelledAt: h.CancelledAt, CancellationReason: h.CancellationReason, BatchID: h.BatchID,
		SourceModule: h.SourceModule, SourceEntityType: h.SourceEntityType, SourceEntityID: h.SourceEntityID, LeadID: h.LeadID,
		CreatedAt: h.CreatedAt, CreatedByMembershipID: h.CreatedByMembershipID,
		ReviewRequired: h.ReviewRequired, ReviewerMembershipID: h.ReviewerMembershipID, Reviews: h.Reviews,
		RemindBeforeMinutes: h.RemindBeforeMinutes, RemindedAt: h.RemindedAt, SeriesID: h.SeriesID, SeriesOccurrenceDate: h.SeriesOccurrenceDate,
	})
}

func stringsOf[T interface {
	~string
	String() string
}](many []T, one T) []string {
	out := make([]string, 0, len(many)+1)
	for _, v := range many {
		out = append(out, v.String())
	}
	if one == "" {
		return out
	}
	if len(out) > 0 && !slices.Contains(out, one.String()) {
		return []string{""} // the single value and the set have nothing in common: match nothing
	}
	return []string{one.String()}
}

func uuidArray(ids []string) []pgtype.UUID {
	out := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		if u := pgUUIDOpt(id); u.Valid {
			out = append(out, u)
		}
	}
	return out
}
