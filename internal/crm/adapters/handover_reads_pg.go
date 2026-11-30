package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/handover"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// HandoverReadsPG is the pgx/sqlc implementation of [command.HandoverLeadReads]: each read is one
// statement (sql/handover.sql) under the company's row-level security, joining the caller's transaction
// when there is one.
type HandoverReadsPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

var _ command.HandoverLeadReads = (*HandoverReadsPG)(nil)

// NewHandoverReadsPG wires the reads.
func NewHandoverReadsPG(pool *pgxpool.Pool, tx *pg.Transactor) *HandoverReadsPG {
	return &HandoverReadsPG{tx: tx, q: db.New(pool)}
}

func (r *HandoverReadsPG) run(ctx context.Context, tenantID tenant.ID, fn func(q *db.Queries) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(r.q.WithTx(tx))
	}
	return r.tx.WithinTxPgx(tenancy.WithID(ctx, tenancy.ID(tenantID.String())), pg.TxScopeTenant, func(_ context.Context, tx pgx.Tx) error {
		return fn(r.q.WithTx(tx))
	})
}

func pgIDs(raw ...string) ([]pgtype.UUID, error) {
	out := make([]pgtype.UUID, 0, len(raw))
	for _, s := range raw {
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("crm handover reads: parse id %q: %w", s, err)
		}
		out = append(out, pgconv.PgUUID(id))
	}
	return out, nil
}

func idString(id pgtype.UUID) string {
	if !id.Valid {
		return ""
	}
	return pgconv.UUIDFromPg(id).String()
}

// LeadLoads satisfies [command.HandoverLeadReads].
func (r *HandoverReadsPG) LeadLoads(ctx context.Context, tenantID tenant.ID, members []string) (map[string]handover.Load, error) {
	ids, err := pgIDs(append([]string{tenantID.String()}, members...)...)
	if err != nil {
		return nil, err
	}
	out := make(map[string]handover.Load, len(members))
	err = r.run(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.HandoverLeadLoads(ctx, db.HandoverLeadLoadsParams{TenantID: ids[0], Members: ids[1:]})
		for _, row := range rows {
			out[idString(row.MemberID)] = handover.Load{Open: int(row.OpenLeads), LastAssignedAt: pgconv.TimeFromPg(row.LastAssignedAt)}
		}
		return qerr
	})
	if err != nil {
		return nil, fmt.Errorf("crm handover reads: loads: %w", err)
	}
	return out, nil
}

// LeadBatch satisfies [command.HandoverLeadReads].
func (r *HandoverReadsPG) LeadBatch(ctx context.Context, tenantID tenant.ID, batchID, from string, receivers []string) (handover.Batch, error) {
	ids, err := pgIDs(tenantID.String(), batchID, from)
	if err != nil {
		return handover.Batch{}, err
	}
	recv, err := pgIDs(receivers...)
	if err != nil {
		return handover.Batch{}, err
	}
	var out handover.Batch
	err = r.run(ctx, tenantID, func(q *db.Queries) error {
		row, qerr := q.HandoverLeadBatch(ctx, db.HandoverLeadBatchParams{TenantID: ids[0], BatchID: ids[1], FromMember: ids[2], Receivers: recv})
		out = handover.Batch{Moved: int(row.Moved), FirstReceiver: idString(row.FirstReceiver)}
		return qerr
	})
	if err != nil {
		return handover.Batch{}, fmt.Errorf("crm handover reads: batch: %w", err)
	}
	return out, nil
}

// LeadsLeftWith satisfies [command.HandoverLeadReads].
func (r *HandoverReadsPG) LeadsLeftWith(ctx context.Context, tenantID tenant.ID, member string) (int, error) {
	ids, err := pgIDs(tenantID.String(), member)
	if err != nil {
		return 0, err
	}
	var n int
	err = r.run(ctx, tenantID, func(q *db.Queries) error {
		stages, qerr := q.CountCrmLeadsByStageForAssignee(ctx, db.CountCrmLeadsByStageForAssigneeParams{TenantID: ids[0], AssigneeMembershipID: ids[1]})
		if qerr != nil {
			return qerr
		}
		for _, s := range stages {
			n += int(s.Leads) // every lead they still hold, in any stage
		}
		reminders, qerr := q.HandoverRemindersLeftOnOthersLeads(ctx, db.HandoverRemindersLeftOnOthersLeadsParams{TenantID: ids[0], Member: ids[1]})
		n += int(reminders)
		return qerr
	})
	if err != nil {
		return 0, fmt.Errorf("crm handover reads: left: %w", err)
	}
	return n, nil
}

// RemindersOnOthersLeads satisfies [command.HandoverLeadReads].
func (r *HandoverReadsPG) RemindersOnOthersLeads(ctx context.Context, tenantID tenant.ID, member string, limit int) ([]command.HeldReminder, error) {
	ids, err := pgIDs(tenantID.String(), member)
	if err != nil {
		return nil, err
	}
	var out []command.HeldReminder
	err = r.run(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.HandoverRemindersOnOthersLeads(ctx, db.HandoverRemindersOnOthersLeadsParams{
			TenantID: ids[0], Member: ids[1], PageSize: int32(limit), //nolint:gosec // a page size
		})
		for _, row := range rows {
			out = append(out, command.HeldReminder{ID: reminder.ID(idString(row.ID)), LeadOwner: idString(row.AssigneeMembershipID)})
		}
		return qerr
	})
	if err != nil {
		return nil, fmt.Errorf("crm handover reads: reminders on others' leads: %w", err)
	}
	return out, nil
}
