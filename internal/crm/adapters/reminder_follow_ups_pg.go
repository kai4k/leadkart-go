package adapters

//go:generate go run ./followupsgen

import (
	"context"
	"fmt"
	"slices"
	"strings"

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

// followUpArgs is every parameter a follow-ups statement takes; its field names are the sqlc Params'
// (follow_up_args_gen.go copies them into each statement's own struct).
// leadArm is which lead group an arm of the read covers: every lead (no scope), the leads of named members, or the pool.
type leadArm int

const (
	allLeads leadArm = iota
	memberLeads
	poolLeads
)

// leadArms splits a lead scope into the arms read on their own: the members' leads (one read, by lead) and the pool
// (one read, in due order); no scope is one arm over every lead.
func leadArms(scope []string) []leadArm {
	if scope == nil {
		return []leadArm{allLeads}
	}
	var arms []leadArm
	if slices.ContainsFunc(scope, func(s string) bool { return s != crmlead.UnassignedPool }) {
		arms = append(arms, memberLeads)
	}
	if slices.Contains(scope, crmlead.UnassignedPool) {
		arms = append(arms, poolLeads)
	}
	return arms
}

type followUpArgs struct {
	TenantID       pgtype.UUID
	Owner, Mine    pgtype.UUID   // invalid = off
	LeadAssignees  []pgtype.UUID // the members whose leads this arm reads (the members arm)
	arm            leadArm
	Types          []string
	LeadIds        []pgtype.UUID //nolint:revive // the name of the sqlc Params field (follow_up_args_gen.go copies by name)
	DueFrom, DueTo pgtype.Timestamptz
	CursorTime     pgtype.Timestamptz
	CursorID       pgtype.UUID
	PageSize       int32
}

func newFollowUpArgs(tid pgtype.UUID, f reminder.FollowUpFilter, limit int32) followUpArgs {
	a := followUpArgs{
		TenantID: tid, Mine: uuidParamOpt(f.Mine), LeadIds: uuidArrayOpt(f.LeadIDs),
		DueFrom: pgconv.PgTimestampPtr(f.DueFrom), DueTo: pgconv.PgTimestampPtr(f.DueTo), PageSize: limit,
	}
	if f.Types != nil {
		a.Types = f.Types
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

// ListFollowUps satisfies [query.FollowUpLister]: the pending reminders in due order, either way. A filter
// naming several owners is read one owner at a time, each through that owner's own index range, and merged: the
// work is bounded by the owners times the page, never by the company. GUC bound from the explicit tenant id.
func (r *ReminderRepository) ListFollowUps(ctx context.Context, tenantID tenant.ID, f reminder.FollowUpFilter, sort listquery.Sort, c pagination.Cursor, pageSize int) (pagination.Page[*reminder.Reminder], error) {
	clamped := pagination.ClampPageSize(pageSize)
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return pagination.Page[*reminder.Reminder]{}, fmt.Errorf("crm reminder repo: parse tenant id %q: %w", tenantID, err)
	}
	limit := int32(clamped) + 1 //nolint:gosec // clamped ≤ 200 by ClampPageSize; +1 is the peek-one-extra row of ADR 0038
	desc := sort.Desc()
	arms := leadArms(f.LeadScope)
	if len(arms) == 0 {
		return pagination.Page[*reminder.Reminder]{Items: []*reminder.Reminder{}}, nil // a scope of nobody: an empty page, no statement
	}
	owners := f.Owners
	if len(owners) == 0 {
		owners = []string{""}
	}
	var members []string
	for _, s := range f.LeadScope {
		if s != crmlead.UnassignedPool {
			members = append(members, s)
		}
	}
	units := len(owners) * len(arms)
	var rows []db.CrmReminder
	err = r.tx.JoinTxPgxTenantSnapshot(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		for _, owner := range owners {
			for _, arm := range arms {
				a := newFollowUpArgs(pgconv.PgUUID(tid), f, limit)
				a.Owner, a.arm, a.LeadAssignees = uuidParamOpt(owner), arm, uuidArrayOpt(members)
				a.bind(desc, c)
				got, err := listFollowUpsBy(ctx, q, sort, a)
				if err != nil {
					return fmt.Errorf("crm reminder repo: list follow-ups: %w", err)
				}
				rows = append(rows, got...)
			}
		}
		return nil
	})
	if err != nil {
		return pagination.Page[*reminder.Reminder]{}, err
	}
	if units > 1 {
		slices.SortStableFunc(rows, func(x, y db.CrmReminder) int {
			c := x.DueAt.Time.Compare(y.DueAt.Time)
			if c == 0 {
				c = strings.Compare(uuidStringOrEmpty(x.ID), uuidStringOrEmpty(y.ID))
			}
			if desc {
				return -c
			}
			return c
		})
		rows = rows[:min(len(rows), int(limit))]
	}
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
	next := ""
	if hasMore && len(items) > 0 {
		last := items[len(items)-1]
		if next, err = pagination.Encode(pagination.Cursor{SortValue: last.DueAt(), ID: last.ID().String(), Key: sort.String()}); err != nil {
			return pagination.Page[*reminder.Reminder]{}, err
		}
	}
	return pagination.Page[*reminder.Reminder]{Items: items, HasMore: hasMore, NextCursor: next}, nil
}

// listFollowUpsBy runs the statement of the sort and the lead group of the arm: a map of the offered sorts to
// their statements is the config.
func listFollowUpsBy(ctx context.Context, q *db.Queries, sort listquery.Sort, a followUpArgs) ([]db.CrmReminder, error) {
	key := sort.String()
	switch {
	case a.arm == memberLeads && key == "due:asc":
		rows, err := q.ListScopedFollowUpsByDueAsc(ctx, a.forListScopedFollowUpsByDueAsc())
		out := make([]db.CrmReminder, len(rows)) // a fenced statement's row type is the table's columns under its own name
		for i, r := range rows {
			out[i] = db.CrmReminder(r)
		}
		return out, err
	case a.arm == memberLeads && key == "due:desc":
		rows, err := q.ListScopedFollowUpsByDueDesc(ctx, a.forListScopedFollowUpsByDueDesc())
		out := make([]db.CrmReminder, len(rows))
		for i, r := range rows {
			out[i] = db.CrmReminder(r)
		}
		return out, err
	case a.arm == poolLeads && key == "due:asc":
		return q.ListPoolFollowUpsByDueAsc(ctx, a.forListPoolFollowUpsByDueAsc())
	case a.arm == poolLeads && key == "due:desc":
		return q.ListPoolFollowUpsByDueDesc(ctx, a.forListPoolFollowUpsByDueDesc())
	case a.arm == allLeads && key == "due:asc":
		return q.ListFollowUpsByDueAsc(ctx, a.forListFollowUpsByDueAsc())
	case a.arm == allLeads && key == "due:desc":
		return q.ListFollowUpsByDueDesc(ctx, a.forListFollowUpsByDueDesc())
	}
	return nil, fmt.Errorf("crm follow-ups: sort %q is not served", sort)
}
