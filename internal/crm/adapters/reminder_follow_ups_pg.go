package adapters

//go:generate go run ./followupwalksqlgen/gen

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

var _ query.FollowUpLister = (*ReminderRepository)(nil)

// MaxLeadSeeks is the most walks a follow-ups read makes (a search that found leads is one walk per lead, each on the lead's own range of the lead index): past it the read is one walk of the company's index,
// the leads, owners, scope and "mine" its residuals, never multiplied by the leads.
const MaxLeadSeeks = 20

// unitKind is which seek a unit of the read is: every pending reminder of the company (no owner named, no scope), the
// reminders one member is assigned (a named owner), the reminders whose lead one member owns, or those whose lead
// nobody owns.
type unitKind int

const (
	companyUnit unitKind = iota
	assigneeUnit
	leadOwnerUnit
	poolUnit
	// leadsUnit is the one read of a search that found more than [MaxLeadSeeks] leads (lead_id = ANY): the named owners are a residual of it.
	leadsUnit
)

// followUpUnit is one seek of a follow-ups read: its kind, the member it names and the one lead it reads (a search that found
// several leads is one unit per lead, each a seek on the lead's own index).
type followUpUnit struct {
	kind   unitKind
	member pgtype.UUID // the assignee (assigneeUnit) or the lead's owner (leadOwnerUnit)
	lead   pgtype.UUID // invalid = every lead
}

// followUpUnits splits a read into its seeks, each served by one index: a named owner (the team filter) is one unit
// per owner; else a scope names one unit per member whose leads it holds and one for the pool if it holds that; no
// scope and no owner is one company-wide unit. A scope of nobody has no unit. A search that found leads is split too, so no
// statement orders what a list of values leaves unordered: one unit per lead (the leads are the caller's own already, and the
// page's leads are judged again on themselves, so the scope's units add nothing there), or one read over all of them past
// [MaxLeadSeeks]. "Mine" splits each unit into its two arms when read (see [mineArms]).
func followUpUnits(f reminder.FollowUpFilter) []followUpUnit {
	units := scopeUnits(f)
	if len(units) == 0 {
		return nil
	}
	if len(uniqueStrings(f.LeadIDs)) > MaxLeadSeeks {
		return []followUpUnit{{kind: leadsUnit}}
	}
	if len(f.LeadIDs) > 0 && len(f.Owners) == 0 {
		units = []followUpUnit{{kind: companyUnit}}
	}
	if len(f.LeadIDs) == 0 {
		return units
	}
	leads := uniqueStrings(f.LeadIDs)
	out := make([]followUpUnit, 0, len(units)*len(leads))
	for _, u := range units {
		for _, l := range leads {
			u.lead = uuidParamOpt(l)
			out = append(out, u)
		}
	}
	return out
}

// scopeUnits is the seek of each owner, scope member or pool the read names, before the filters that split further.
func scopeUnits(f reminder.FollowUpFilter) []followUpUnit {
	var units []followUpUnit
	switch {
	case len(f.Owners) > 0:
		for _, o := range uniqueStrings(f.Owners) {
			units = append(units, followUpUnit{kind: assigneeUnit, member: uuidParamOpt(o)})
		}
	case f.LeadScope == nil:
		units = append(units, followUpUnit{kind: companyUnit})
	default:
		for _, m := range uniqueStrings(f.LeadScope) {
			if m == crmlead.UnassignedPool {
				continue
			}
			units = append(units, followUpUnit{kind: leadOwnerUnit, member: uuidParamOpt(m)})
		}
		if slices.Contains(f.LeadScope, crmlead.UnassignedPool) {
			units = append(units, followUpUnit{kind: poolUnit})
		}
	}
	return units
}

func uniqueStrings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// The walk each plan runs: the index its statement's `walk` selector names (the seek) and the member and lead that seek names.
const (
	walkCompany  = "company"  // idx_crm_reminders_tenant_pending_due
	walkAssignee = "assignee" // idx_crm_reminders_pending_assignee_due
	walkHeld     = "held"     // idx_crm_reminders_pending_responsible_due
	walkOwner    = "owner"    // idx_crm_reminders_owner_pending_due
	walkPool     = "pool"     // idx_crm_reminders_pool_pending_due
	walkLead     = "lead"     // idx_crm_reminders_tenant_lead_due
)

// walkPlan is one walk of a follow-ups read.
type walkPlan struct {
	walk         string
	member, lead pgtype.UUID
}

// walkPlans turns the units of a read into its walks, each on the one index that serves its axis, every other filter a residual of it: a lead
// (a search that found leads) is its own range of the lead index; a named owner, one assignee's index; "mine" the two (assigned to the member,
// held for them), once whatever the scope names (the scope is a residual of those); a scope without "mine", one lead owner's index per member and
// the pool's; else the company's. More than [MaxLeadSeeks] walks is not worth the round trips: the company's walk, the owners, the scope, the
// searched leads and "mine" its residuals (short pages are the answer to a filter too wide for an index of its own).
func walkPlans(units []followUpUnit, mine pgtype.UUID) []walkPlan {
	var plans []walkPlan
	add := func(p walkPlan) {
		if !slices.Contains(plans, p) {
			plans = append(plans, p)
		}
	}
	for _, u := range units {
		switch {
		case u.lead.Valid:
			add(walkPlan{walk: walkLead, lead: u.lead})
		case u.kind == assigneeUnit:
			add(walkPlan{walk: walkAssignee, member: u.member})
		case mine.Valid:
			add(walkPlan{walk: walkAssignee, member: mine})
			add(walkPlan{walk: walkHeld, member: mine})
		case u.kind == leadOwnerUnit:
			add(walkPlan{walk: walkOwner, member: u.member})
		case u.kind == poolUnit:
			add(walkPlan{walk: walkPool})
		default:
			add(walkPlan{walk: walkCompany})
		}
	}
	if len(plans) > MaxLeadSeeks {
		return []walkPlan{{walk: walkCompany}}
	}
	return plans
}

// followUpKey is a reminder's place in the worklist's sorts: its due time and id.
type followUpKey struct {
	due time.Time
	id  string
}

func followUpKeyOrder(desc bool) func(a, b followUpKey) int {
	return func(a, b followUpKey) int {
		c := a.due.Compare(b.due)
		if c == 0 {
			c = strings.Compare(a.id, b.id)
		}
		if desc {
			return -c
		}
		return c
	}
}

// followUpWalkArgs is what every walk of one read shares: the filters and the keyset bound.
type followUpWalkArgs struct {
	tenant         pgtype.UUID
	types          []string
	owners         []pgtype.UUID // any of; nil = off
	mine           pgtype.UUID
	seekLeads      []pgtype.UUID // nil = off
	scoped         bool
	scopeMembers   []pgtype.UUID
	scopePool      bool
	dueFrom, dueTo pgtype.Timestamptz
	cursorTime     pgtype.Timestamptz
	cursorID       pgtype.UUID
	pageSize       int32 // the page and its look-ahead row
}

func newFollowUpWalkArgs(tid pgtype.UUID, f reminder.FollowUpFilter, plans []walkPlan, limit int32, desc bool, c pagination.Cursor) followUpWalkArgs {
	a := followUpWalkArgs{
		tenant: tid, types: f.Types, owners: uuidArrayOpt(f.Owners), mine: uuidParamOpt(f.Mine), scoped: f.LeadScope != nil,
		dueFrom: pgconv.PgTimestampPtr(f.DueFrom), dueTo: pgconv.PgTimestampPtr(f.DueTo), pageSize: limit,
	}
	if f.LeadScope != nil {
		a.scopePool = slices.Contains(f.LeadScope, crmlead.UnassignedPool)
		a.scopeMembers = uuidArrayOpt(slices.DeleteFunc(slices.Clone(f.LeadScope), func(s string) bool { return s == crmlead.UnassignedPool }))
	}
	// the walks that are not one lead's keep the searched leads as a residual
	if len(f.LeadIDs) > 0 && !slices.ContainsFunc(plans, func(p walkPlan) bool { return p.walk == walkLead }) {
		a.seekLeads = uuidArrayOpt(uniqueStrings(f.LeadIDs))
	}
	a.cursorTime = pgconv.PgRequiredTimestamp(pagination.FirstPageTime(desc))
	a.cursorID = pgconv.PgUUID(uuid.Max)
	if !desc {
		a.cursorID = pgconv.PgUUID(uuid.Nil)
	}
	if c.ID != "" {
		a.cursorID = uuidParamOpt(c.ID)
		a.cursorTime = pgconv.PgRequiredTimestamp(c.SortValue)
	}
	return a
}

// hasResidual says whether the plan's walk keeps every entry of its index it reads (it stops at the page) or judges some by a residual (it reads up
// to its share of the scan budget to find the page).
func (a followUpWalkArgs) hasResidual(p walkPlan) bool {
	armOfMine := a.mine.Valid && p.member == a.mine && (p.walk == walkAssignee || p.walk == walkHeld)
	return a.types != nil || p.walk == walkLead ||
		(a.scoped && p.walk != walkOwner && p.walk != walkPool) || (a.owners != nil && p.walk != walkAssignee) || (a.mine.Valid && !armOfMine) || (a.seekLeads != nil && p.walk != walkLead)
}

// ListFollowUps satisfies [query.FollowUpLister]: the pending reminders in due order, either way, as walks under the list scan budget
// ([pagination.ScanBudget]; ADR 0089, PROGRAM.md LIST SCAN BUDGET). Each plan (see [walkPlans]) is a budgeted walk of the index that serves its
// axis, an equal share of the budget each (at least the page and its look-ahead row); the walks are merged by [pagination.MergeWalks], so the page is
// complete up to the earliest key a walk stopped at. The caller's lead scope is a residual of every walk on the lead owner projected onto the reminder
// (which lags), and the page's leads are judged again on the leads themselves, by primary key: who may see a row never rests on the projection. A read
// that spent its budget before the page filled, or whose page that check left short, answers the short page it has, with has_more and a cursor on the
// last key it scanned. The walks and the page's rows are read in one REPEATABLE READ snapshot.
func (r *ReminderRepository) ListFollowUps(ctx context.Context, tenantID tenant.ID, f reminder.FollowUpFilter, sort listquery.Sort, c pagination.Cursor, pageSize int) (pagination.Page[*reminder.Reminder], error) {
	clamped := pagination.ClampPageSize(pageSize)
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return pagination.Page[*reminder.Reminder]{}, fmt.Errorf("crm reminder repo: parse tenant id %q: %w", tenantID, err)
	}
	units := followUpUnits(f)
	if len(units) == 0 {
		return pagination.Page[*reminder.Reminder]{Items: []*reminder.Reminder{}}, nil // a scope of nobody: an empty page, no statement
	}
	desc := sort.Desc()
	limit := clamped + 1 // the look-ahead row of ADR 0038
	plans := walkPlans(units, uuidParamOpt(f.Mine))
	args := newFollowUpWalkArgs(pgconv.PgUUID(tid), f, plans, int32(limit), desc, c) //nolint:gosec // G115: at most 201
	var items []*reminder.Reminder
	var resume *followUpKey
	err = r.tx.JoinTxPgxTenantSnapshot(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		keys, stop, err := walkFollowUps(ctx, q, sort, plans, args, limit)
		if err != nil {
			return err
		}
		items, err = followUpsByKeys(ctx, q, args.tenant, f.LeadScope, keys)
		if err == nil && len(items) < limit && resume == nil {
			resume = stop
		}
		return err
	})
	if err != nil {
		return pagination.Page[*reminder.Reminder]{}, err
	}
	bind := pagination.BindTenant(pagination.ListCrmFollowUps, tenantID)
	cursorOf := func(due time.Time, id string) pagination.Cursor {
		return pagination.Cursor{SortValue: due, ID: id, Key: sort.String()}
	}
	var resumeCursor *pagination.Cursor
	if resume != nil {
		rc := cursorOf(resume.due, resume.id)
		resumeCursor = &rc
	}
	page, err := pagination.BuildWalkPage(items, clamped, resumeCursor, bind, func(it *reminder.Reminder) pagination.Cursor { return cursorOf(it.DueAt(), it.ID().String()) })
	if err != nil {
		return pagination.Page[*reminder.Reminder]{}, fmt.Errorf("crm reminder repo: encode cursor: %w", err)
	}
	return page, nil
}

// walkFollowUps runs the plans' walks and merges them: the keys of the matching reminders in the sort's order, at most limit, and the key the merged
// read may only be trusted up to (the earliest a walk stopped at before the end of its index; nil when every walk reached its end).
func walkFollowUps(ctx context.Context, q *db.Queries, sort listquery.Sort, plans []walkPlan, a followUpWalkArgs, limit int) (keys []followUpKey, stop *followUpKey, err error) {
	share := pagination.ScanBudget
	if len(plans) > 1 {
		share = max(pagination.ScanBudget/len(plans), limit)
	}
	outcomes := make([]pagination.WalkOutcome[followUpKey], 0, len(plans))
	for _, p := range plans {
		rows, err := walkFollowUpsOf(ctx, q, sort, p, a, int32(share)) //nolint:gosec // G115: at most 1,000
		if err != nil {
			return nil, nil, fmt.Errorf("crm reminder repo: list follow-ups: %w", err)
		}
		found, end := pagination.ResolveWalk(rows, limit, share)
		outcomes = append(outcomes, pagination.WalkOutcome[followUpKey]{Keys: found, Stop: end})
	}
	order := followUpKeyOrder(sort.Desc())
	if len(plans) == 1 {
		return outcomes[0].Keys, outcomes[0].Stop, nil
	}
	// a reminder assigned to the member and held for them is read by both arms: merge two pages' worth, then count it once
	merged, horizon := pagination.MergeWalks(outcomes, order, 2*limit)
	merged = slices.CompactFunc(merged, func(x, y followUpKey) bool { return x.id == y.id })
	merged = merged[:min(len(merged), limit)]
	if len(merged) == limit {
		last := merged[limit-1]
		horizon = &last // a full page: what lies past it is not in it, which a page the scope check leaves short resumes at
	}
	return merged, horizon, nil
}

// keepLeadsInScope drops the rows whose lead the scope does not name, judged on the lead itself (its owner now), by primary key: one statement
// over the page's leads.
func keepLeadsInScope(ctx context.Context, q *db.Queries, tid pgtype.UUID, scope []string, rows []db.CrmReminder) ([]db.CrmReminder, error) {
	if len(rows) == 0 {
		return rows, nil
	}
	leadIDs := make([]pgtype.UUID, 0, len(rows))
	for _, r := range rows {
		leadIDs = append(leadIDs, r.LeadID)
	}
	var members []string
	for _, s := range scope {
		if s != crmlead.UnassignedPool {
			members = append(members, s)
		}
	}
	ok, err := q.ListLeadsInScope(ctx, db.ListLeadsInScopeParams{
		TenantID: tid, LeadIds: leadIDs, Members: uuidArrayOpt(members), Pool: slices.Contains(scope, crmlead.UnassignedPool),
	})
	if err != nil {
		return nil, fmt.Errorf("crm reminder repo: check the page's leads against the scope: %w", err)
	}
	visible := make(map[pgtype.UUID]bool, len(ok))
	for _, id := range ok {
		visible[id] = true
	}
	return slices.DeleteFunc(slices.Clone(rows), func(r db.CrmReminder) bool { return !visible[r.LeadID] }), nil
}

// walkFollowUpsOf runs one plan's walk of the sort and answers its rows as keys.
func walkFollowUpsOf(ctx context.Context, q *db.Queries, sort listquery.Sort, p walkPlan, a followUpWalkArgs, budget int32) ([]pagination.WalkRow[followUpKey], error) {
	params := db.WalkFollowUpsByDueAscParams{
		ScanBudget: budget, CursorTime: a.cursorTime, CursorID: a.cursorID, Walk: p.walk, Types: a.types, Owners: a.owners, Mine: a.mine, SeekLeads: a.seekLeads,
		Scoped: a.scoped, TenantID: a.tenant, ScopeMembers: a.scopeMembers, ScopePool: a.scopePool, WalkMember: p.member, WalkLead: p.lead,
		DueFrom: a.dueFrom, DueTo: a.dueTo, HasResidual: a.hasResidual(p), PageSize: a.pageSize,
	}
	var rows []db.WalkFollowUpsByDueAscRow
	var err error
	switch sort.String() {
	case "due:asc":
		rows, err = q.WalkFollowUpsByDueAsc(ctx, params)
	case "due:desc":
		var got []db.WalkFollowUpsByDueDescRow
		got, err = q.WalkFollowUpsByDueDesc(ctx, db.WalkFollowUpsByDueDescParams(params))
		rows = make([]db.WalkFollowUpsByDueAscRow, len(got))
		for i, x := range got {
			rows[i] = db.WalkFollowUpsByDueAscRow(x)
		}
	default:
		return nil, fmt.Errorf("crm follow-ups: sort %q is not served", sort)
	}
	if err != nil {
		return nil, err
	}
	out := make([]pagination.WalkRow[followUpKey], len(rows))
	for i, x := range rows {
		out[i] = pagination.WalkRow[followUpKey]{Key: followUpKey{due: x.DueAt.Time, id: uuidStringOrEmpty(x.ID)}, Matched: x.Matched, IsLast: x.IsLast, Scanned: x.Scanned, N: x.N}
	}
	return out, nil
}

// followUpsByKeys reads the reminders of the keys a walk answered, in the keys' order.
func followUpsByKeys(ctx context.Context, q *db.Queries, tid pgtype.UUID, scope []string, keys []followUpKey) ([]*reminder.Reminder, error) {
	if len(keys) == 0 {
		return []*reminder.Reminder{}, nil
	}
	ids := make([]pgtype.UUID, len(keys))
	for i, k := range keys {
		ids[i] = uuidParamOpt(k.id)
	}
	rows, err := q.ListFollowUpsByIDs(ctx, db.ListFollowUpsByIDsParams{TenantID: tid, Ids: ids})
	if err != nil {
		return nil, fmt.Errorf("crm reminder repo: read the follow-ups page: %w", err)
	}
	if scope != nil {
		if rows, err = keepLeadsInScope(ctx, q, tid, scope, rows); err != nil {
			return nil, err
		}
	}
	byID := make(map[string]db.CrmReminder, len(rows))
	for _, row := range rows {
		byID[uuidStringOrEmpty(row.ID)] = row
	}
	out := make([]*reminder.Reminder, 0, len(keys))
	for _, k := range keys {
		row, ok := byID[k.id]
		if !ok {
			continue // the lead scope dropped it (the projection lags); one snapshot reads the walk and the page, and a reminder is never deleted
		}
		hydrated, err := rowToReminder(row)
		if err != nil {
			return nil, err
		}
		out = append(out, hydrated)
	}
	return out, nil
}
