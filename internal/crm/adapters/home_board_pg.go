package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
)

// home_board_pg.go — the Home's manager widgets (PBI-37, the Home's CRMBoard port).

// board runs one widget read in a short tenant transaction.
func (h *HomeFacts) board(ctx context.Context, tenantID tenancy.ID, what string, fn func(ctx context.Context, q *db.Queries, tenant pgtype.UUID) error) error {
	tid, err := pgconv.ParseUUID("tenant", tenantID.String())
	if err != nil {
		return fmt.Errorf("crm home: %s: tenant: %w", what, err)
	}
	err = h.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, h.q.WithTx(tx), tid)
	})
	if err != nil {
		return fmt.Errorf("crm home: %s: %w", what, err)
	}
	return nil
}

// TeamOverdue counts the scope's overdue follow-ups per assignee.
func (h *HomeFacts) TeamOverdue(ctx context.Context, tenantID tenancy.ID, s homefacts.OwnerScope, now time.Time, rows int) (homefacts.AssigneeCounts, error) {
	var out homefacts.AssigneeCounts
	members, err := pgconv.ParseUUIDs("member", s.Members)
	if err != nil {
		return out, fmt.Errorf("crm home: team overdue: members: %w", err)
	}
	err = h.board(ctx, tenantID, "team overdue", func(ctx context.Context, q *db.Queries, tenant pgtype.UUID) error {
		got, err := q.HomeTeamOverdue(ctx, db.HomeTeamOverdueParams{
			TenantID: tenant, Now: pgconv.PgTimestamp(now),
			OwnerRestricted: s.Restricted, OwnerMembers: members, OwnerPool: s.Pool, RowLimit: int32(rows), //nolint:gosec // a widget row count, a constant
		})
		for _, r := range got {
			out.Total = r.Total
			out.Rows = append(out.Rows, homefacts.AssigneeCount{MembershipID: pgconv.UUIDFromPg(r.Member).String(), Count: r.N})
		}
		return err
	})
	return out, err
}

// LeadPool counts the unassigned open leads.
func (h *HomeFacts) LeadPool(ctx context.Context, tenantID tenancy.ID, dayStart time.Time) (homefacts.LeadPool, error) {
	var out homefacts.LeadPool
	err := h.board(ctx, tenantID, "lead pool", func(ctx context.Context, q *db.Queries, tenant pgtype.UUID) error {
		r, err := q.HomeLeadPool(ctx, db.HomeLeadPoolParams{TenantID: tenant, DayStart: pgconv.PgTimestamp(dayStart)})
		out = homefacts.LeadPool{Count: r.N, NewToday: r.NewToday}
		out.Oldest = pgconv.TimePtrFromPg(r.Oldest)
		return err
	})
	return out, err
}

// HotNotCalled lists the scope's hot open leads not called since `before`.
func (h *HomeFacts) HotNotCalled(ctx context.Context, tenantID tenancy.ID, s homefacts.OwnerScope, before time.Time, rows int) (homefacts.HotLeads, error) {
	var out homefacts.HotLeads
	members, err := pgconv.ParseUUIDs("member", s.Members)
	if err != nil {
		return out, fmt.Errorf("crm home: hot not called: members: %w", err)
	}
	err = h.board(ctx, tenantID, "hot not called", func(ctx context.Context, q *db.Queries, tenant pgtype.UUID) error {
		got, err := q.HomeHotNotCalled(ctx, db.HomeHotNotCalledParams{
			TenantID: tenant, Before: pgconv.PgTimestamp(before),
			OwnerRestricted: s.Restricted, OwnerMembers: members, OwnerPool: s.Pool, RowLimit: int32(rows), //nolint:gosec // a widget row count, a constant
		})
		for _, r := range got {
			out.Count = r.Total
			l := homefacts.HotLead{ID: pgconv.UUIDFromPg(r.ID).String(), Name: r.ContactName, City: r.City, Stage: r.Stage}
			l.LastContacted = pgconv.TimePtrFromPg(r.LastContactedAt)
			out.Rows = append(out.Rows, l)
		}
		return err
	})
	return out, err
}

// LeadLoad counts the scope's open leads per assignee.
func (h *HomeFacts) LeadLoad(ctx context.Context, tenantID tenancy.ID, s homefacts.OwnerScope, rows int) (homefacts.AssigneeCounts, error) {
	var out homefacts.AssigneeCounts
	members, err := pgconv.ParseUUIDs("member", s.Members)
	if err != nil {
		return out, fmt.Errorf("crm home: lead load: members: %w", err)
	}
	err = h.board(ctx, tenantID, "lead load", func(ctx context.Context, q *db.Queries, tenant pgtype.UUID) error {
		got, err := q.HomeLeadLoad(ctx, db.HomeLeadLoadParams{TenantID: tenant, OwnerRestricted: s.Restricted, OwnerMembers: members, RowLimit: int32(rows)}) //nolint:gosec // a widget row count, a constant
		for _, r := range got {
			out.Total = r.Total
			out.Rows = append(out.Rows, homefacts.AssigneeCount{MembershipID: pgconv.UUIDFromPg(r.Member).String(), Count: r.N})
		}
		return err
	})
	return out, err
}

// Pipeline counts the scope's open leads by stage and those closed in [from, until).
func (h *HomeFacts) Pipeline(ctx context.Context, tenantID tenancy.ID, s homefacts.OwnerScope, from, until time.Time) (homefacts.Pipeline, error) {
	var out homefacts.Pipeline
	members, err := pgconv.ParseUUIDs("member", s.Members)
	if err != nil {
		return out, fmt.Errorf("crm home: pipeline: members: %w", err)
	}
	err = h.board(ctx, tenantID, "pipeline", func(ctx context.Context, q *db.Queries, tenant pgtype.UUID) error {
		open, err := q.HomePipelineOpen(ctx, db.HomePipelineOpenParams{TenantID: tenant, OwnerRestricted: s.Restricted, OwnerMembers: members, OwnerPool: s.Pool})
		if err != nil {
			return err
		}
		for _, r := range open {
			out.Open = append(out.Open, homefacts.StateCount{State: r.Stage, Count: r.N})
		}
		c, err := q.HomePipelineClosed(ctx, db.HomePipelineClosedParams{
			TenantID: tenant, FromAt: pgconv.PgTimestamp(from), Until: pgconv.PgTimestamp(until),
			OwnerRestricted: s.Restricted, OwnerMembers: members, OwnerPool: s.Pool,
		})
		out.Converted, out.Lost = c.Converted, c.Lost
		return err
	})
	return out, err
}
