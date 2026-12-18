package adapters

//go:generate go run ./followupsgen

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

// maxScopeRounds is how many times a page is refilled when the scope check drops rows (the projection of the lead's
// owner lags the lead): the third round ends the read, the page may be short, and it still carries the next cursor.
const maxScopeRounds = 3

// MaxLeadSeeks is the most leads a follow-ups search reads one seek each (each on the lead's own range of the lead index): past it the search
// is one read over all the leads, the owners named a residual of it, never multiplied by the leads.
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

// followUpArgs is every parameter a follow-ups statement takes; its field names are the sqlc Params'
// (follow_up_args_gen.go copies them into each statement's own struct).
type followUpArgs struct {
	TenantID       pgtype.UUID
	Owner          pgtype.UUID // invalid = off
	MineAssigned   pgtype.UUID // "my reminders", the arm of the ones assigned to the member (invalid = off)
	MineHeld       pgtype.UUID // "my reminders", the arm of the ones held for the member (invalid = off)
	Lead           pgtype.UUID // the one lead read; invalid = every lead
	LeadOwner      pgtype.UUID // the owned-leads statements: the member whose leads they read
	Types          []string
	SeekLeads      []pgtype.UUID // the leads of a leadsUnit
	Owners         []pgtype.UUID // the owners named, any of them, a residual of a leadsUnit; nil = off
	DueFrom, DueTo pgtype.Timestamptz
	CursorTime     pgtype.Timestamptz
	CursorID       pgtype.UUID
	PageSize       int32
}

func newFollowUpArgs(tid pgtype.UUID, f reminder.FollowUpFilter, limit int32) followUpArgs {
	a := followUpArgs{
		TenantID: tid,
		DueFrom:  pgconv.PgTimestampPtr(f.DueFrom), DueTo: pgconv.PgTimestampPtr(f.DueTo), PageSize: limit,
	}
	if f.Types != nil {
		a.Types = f.Types
	}
	a.Owners = uuidArrayOpt(f.Owners)
	if len(f.LeadIDs) > 0 {
		a.SeekLeads = uuidArrayOpt(uniqueStrings(f.LeadIDs))
	}
	return a
}

// bind sets the keyset bound: the cursor's, or the first page's for the direction.
func (a *followUpArgs) bind(desc bool, c pagination.Cursor) {
	a.CursorTime = pgconv.PgRequiredTimestamp(pagination.FirstPageTime(desc))
	a.CursorID = pgconv.PgUUID(uuid.Max)
	if !desc {
		a.CursorID = pgconv.PgUUID(uuid.Nil)
	}
	if c.ID != "" {
		a.CursorID = uuidParamOpt(c.ID)
		a.CursorTime = pgconv.PgRequiredTimestamp(c.SortValue)
	}
}

// ListFollowUps satisfies [query.FollowUpLister]: the pending reminders in due order, either way. The read is bounded
// by the page, never by the company or the team: each unit (see [followUpUnits]) is one seek on a partial index, its
// limit the page, and the units are merged by due time and id. Who may see a row never rests on the projected lead
// owner, which lags: the page's leads are checked against the caller's scope on the leads themselves, by primary key, in
// the same snapshot; a row that fails is dropped and the page is refilled from the cursor, at most [maxScopeRounds]
// times (a short page still carries the next cursor). GUC bound from the explicit tenant id.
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
	limit := int32(clamped) + 1 //nolint:gosec // clamped ≤ 200 by ClampPageSize; +1 is the peek-one-extra row of ADR 0038
	var rows []db.CrmReminder
	more := false
	var examined db.CrmReminder // the last row read, kept or dropped: where the next cursor stands when the page is short
	err = r.tx.JoinTxPgxTenantSnapshot(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		cursor := c
		rounds := maxScopeRounds
		if f.LeadScope == nil {
			rounds = 1 // nothing to check: no scope
		}
		for round := 0; round < rounds; round++ {
			page, anyMore, err := readFollowUpUnits(ctx, q, units, uuidParamOpt(f.Mine), newFollowUpArgs(pgconv.PgUUID(tid), f, limit), sort, cursor)
			if err != nil {
				return err
			}
			more = anyMore
			if len(page) > 0 {
				examined = page[len(page)-1]
			}
			if f.LeadScope != nil {
				if page, err = keepLeadsInScope(ctx, q, pgconv.PgUUID(tid), f.LeadScope, page); err != nil {
					return err
				}
			}
			rows = append(rows, page...)
			if len(rows) >= int(limit) || !more {
				break
			}
			cursor = pagination.Cursor{SortValue: examined.DueAt.Time, ID: uuidStringOrEmpty(examined.ID), Key: sort.String()}
		}
		return nil
	})
	if err != nil {
		return pagination.Page[*reminder.Reminder]{}, err
	}
	return followUpPage(tenantID, rows, clamped, more, examined, sort)
}

// followUpPage builds the page from the rows kept: the first clamped of them, with the cursor on the last item of a full
// page, or on the last row READ when the scope check left the page short and more rows exist beyond what was read.
func followUpPage(tenantID tenant.ID, rows []db.CrmReminder, clamped int, more bool, examined db.CrmReminder, sort listquery.Sort) (pagination.Page[*reminder.Reminder], error) {
	hasMore := len(rows) > clamped
	if hasMore {
		rows = rows[:clamped]
	}
	items := make([]*reminder.Reminder, 0, len(rows))
	for _, row := range rows {
		hydrated, err := rowToReminder(row)
		if err != nil {
			return pagination.Page[*reminder.Reminder]{}, err
		}
		items = append(items, hydrated)
	}
	var next string
	var err error
	switch {
	case hasMore && len(items) > 0:
		last := items[len(items)-1]
		next, err = followUpCursor(tenantID, last.DueAt(), last.ID().String(), sort)
	case !hasMore && more && examined.ID.Valid:
		hasMore = true
		next, err = followUpCursor(tenantID, examined.DueAt.Time, uuidStringOrEmpty(examined.ID), sort)
	}
	if err != nil {
		return pagination.Page[*reminder.Reminder]{}, err
	}
	return pagination.Page[*reminder.Reminder]{Items: items, HasMore: hasMore, NextCursor: next}, nil
}

func followUpCursor(tenantID tenant.ID, due time.Time, id string, sort listquery.Sort) (string, error) {
	s, err := pagination.Encode(pagination.Cursor{SortValue: due, ID: id, Key: sort.String()}, pagination.BindTenant(pagination.ListCrmFollowUps, tenantID))
	if err != nil {
		return "", fmt.Errorf("crm reminder repo: encode cursor: %w", err)
	}
	return s, nil
}

// readFollowUpUnits runs every unit from the cursor and merges their rows by due time and id, cut to one page and the
// peek row. more says rows may exist past what came back (the merged set reached the limit).
func readFollowUpUnits(ctx context.Context, q *db.Queries, units []followUpUnit, mine pgtype.UUID, base followUpArgs, sort listquery.Sort, c pagination.Cursor) ([]db.CrmReminder, bool, error) {
	desc := sort.Desc()
	var all []db.CrmReminder
	reads := 0
	for _, u := range units {
		for _, arm := range mineArms(mine) {
			a := base
			arm(&a)
			a.Lead = u.lead
			switch u.kind {
			case assigneeUnit:
				a.Owner = u.member
			case leadOwnerUnit:
				a.LeadOwner = u.member
			}
			a.bind(desc, c)
			got, err := listFollowUpsBy(ctx, q, sort, u.kind, a)
			if err != nil {
				return nil, false, fmt.Errorf("crm reminder repo: list follow-ups: %w", err)
			}
			all = append(all, got...)
			reads++
		}
	}
	if reads > 1 {
		slices.SortStableFunc(all, func(x, y db.CrmReminder) int {
			c := x.DueAt.Time.Compare(y.DueAt.Time)
			if c == 0 {
				c = strings.Compare(uuidStringOrEmpty(x.ID), uuidStringOrEmpty(y.ID))
			}
			if desc {
				return -c
			}
			return c
		})
		all = slices.CompactFunc(all, func(x, y db.CrmReminder) bool { return x.ID == y.ID }) // a reminder assigned to the member and held for them is read by both arms
	}
	all = slices.CompactFunc(all, func(x, y db.CrmReminder) bool { return x.ID == y.ID }) // a reminder both assigned to and held for the member is read by both arms
	more := len(all) >= int(base.PageSize)                                                // counted once the arms' shared reminders are one: the page and its look-ahead row
	return all[:min(len(all), int(base.PageSize))], more, nil
}

// keepLeadsInScope drops the rows whose lead the scope does not name, judged on the lead itself (its owner now), by
// primary key: one statement over the page's leads.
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

// listFollowUpsBy runs the statement of the sort and the unit kind: a map of the offered sorts to their statements is
// the config.
func listFollowUpsBy(ctx context.Context, q *db.Queries, sort listquery.Sort, kind unitKind, a followUpArgs) ([]db.CrmReminder, error) {
	key := sort.String()
	switch {
	case kind == leadOwnerUnit && key == "due:asc":
		return q.ListOwnedFollowUpsByDueAsc(ctx, a.forListOwnedFollowUpsByDueAsc())
	case kind == leadOwnerUnit && key == "due:desc":
		return q.ListOwnedFollowUpsByDueDesc(ctx, a.forListOwnedFollowUpsByDueDesc())
	case kind == poolUnit && key == "due:asc":
		return q.ListPoolFollowUpsByDueAsc(ctx, a.forListPoolFollowUpsByDueAsc())
	case kind == poolUnit && key == "due:desc":
		return q.ListPoolFollowUpsByDueDesc(ctx, a.forListPoolFollowUpsByDueDesc())
	case kind == leadsUnit && key == "due:asc":
		return q.ListLeadsFollowUpsByDueAsc(ctx, a.forListLeadsFollowUpsByDueAsc())
	case kind == leadsUnit && key == "due:desc":
		return q.ListLeadsFollowUpsByDueDesc(ctx, a.forListLeadsFollowUpsByDueDesc())
	case key == "due:asc":
		return q.ListFollowUpsByDueAsc(ctx, a.forListFollowUpsByDueAsc())
	case key == "due:desc":
		return q.ListFollowUpsByDueDesc(ctx, a.forListFollowUpsByDueDesc())
	}
	return nil, fmt.Errorf("crm follow-ups: sort %q is not served", sort)
}

// mineArms are the reads "my reminders" splits into, each a seek on its own partial index: the reminders assigned to the
// member and the ones held for them (their assignee has left). Nobody named is one read with neither arm set.
func mineArms(mine pgtype.UUID) []func(*followUpArgs) {
	if !mine.Valid {
		return []func(*followUpArgs){func(*followUpArgs) {}}
	}
	return []func(*followUpArgs){
		func(a *followUpArgs) { a.MineAssigned = mine },
		func(a *followUpArgs) { a.MineHeld = mine },
	}
}
