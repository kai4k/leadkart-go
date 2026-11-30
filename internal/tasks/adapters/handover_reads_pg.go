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
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters/db"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// HandoverReadsPG is the pgx/sqlc implementation of [command.HandoverTaskReads]: each read is one
// statement (sql/handover.sql) under the company's row-level security, joining the caller's transaction
// when there is one.
type HandoverReadsPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

var _ command.HandoverTaskReads = (*HandoverReadsPG)(nil)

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

func handoverIDs(raw ...string) ([]pgtype.UUID, error) {
	out := make([]pgtype.UUID, 0, len(raw))
	for _, s := range raw {
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("tasks handover reads: parse id %q: %w", s, err)
		}
		out = append(out, pgconv.PgUUID(id))
	}
	return out, nil
}

func handoverIDString(id pgtype.UUID) string {
	if !id.Valid {
		return ""
	}
	return pgconv.UUIDFromPg(id).String()
}

// TaskLoads satisfies [command.HandoverTaskReads].
func (r *HandoverReadsPG) TaskLoads(ctx context.Context, tenantID tenant.ID, members []string) (map[string]handover.Load, error) {
	ids, err := handoverIDs(append([]string{tenantID.String()}, members...)...)
	if err != nil {
		return nil, err
	}
	out := make(map[string]handover.Load, len(members))
	err = r.run(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.HandoverTaskLoads(ctx, db.HandoverTaskLoadsParams{TenantID: ids[0], Members: ids[1:]})
		for _, row := range rows {
			out[handoverIDString(row.MemberID)] = handover.Load{Open: int(row.OpenTasks), LastAssignedAt: pgconv.TimeFromPg(row.LastAssignedAt)}
		}
		return qerr
	})
	if err != nil {
		return nil, fmt.Errorf("tasks handover reads: loads: %w", err)
	}
	return out, nil
}

// TaskBatch satisfies [command.HandoverTaskReads].
func (r *HandoverReadsPG) TaskBatch(ctx context.Context, tenantID tenant.ID, batchID, from string, receivers []string) (handover.Batch, error) {
	ids, err := handoverIDs(tenantID.String(), batchID, from)
	if err != nil {
		return handover.Batch{}, err
	}
	recv, err := handoverIDs(receivers...)
	if err != nil {
		return handover.Batch{}, err
	}
	var out handover.Batch
	err = r.run(ctx, tenantID, func(q *db.Queries) error {
		row, qerr := q.HandoverTaskBatch(ctx, db.HandoverTaskBatchParams{TenantID: ids[0], BatchID: ids[1], FromMember: ids[2], Receivers: recv})
		out = handover.Batch{Moved: int(row.Moved), FirstReceiver: handoverIDString(row.FirstReceiver)}
		return qerr
	})
	if err != nil {
		return handover.Batch{}, fmt.Errorf("tasks handover reads: batch: %w", err)
	}
	return out, nil
}

// TasksLeftWith satisfies [command.HandoverTaskReads].
func (r *HandoverReadsPG) TasksLeftWith(ctx context.Context, tenantID tenant.ID, member string) (int, error) {
	ids, err := handoverIDs(tenantID.String(), member)
	if err != nil {
		return 0, err
	}
	var n int64
	err = r.run(ctx, tenantID, func(q *db.Queries) (qerr error) {
		n, qerr = q.HandoverTasksLeftWith(ctx, db.HandoverTasksLeftWithParams{TenantID: ids[0], Member: ids[1]})
		return qerr
	})
	if err != nil {
		return 0, fmt.Errorf("tasks handover reads: left: %w", err)
	}
	return int(n), nil
}

// TasksOnOthersLeads satisfies [command.HandoverTaskReads].
func (r *HandoverReadsPG) TasksOnOthersLeads(ctx context.Context, tenantID tenant.ID, member string, limit int) ([]command.HeldTask, error) {
	ids, err := handoverIDs(tenantID.String(), member)
	if err != nil {
		return nil, err
	}
	var out []command.HeldTask
	err = r.run(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.HandoverTasksOnOthersLeads(ctx, db.HandoverTasksOnOthersLeadsParams{
			TenantID: ids[0], Member: ids[1], PageSize: int32(limit), //nolint:gosec // a page size
		})
		for _, row := range rows {
			out = append(out, command.HeldTask{ID: workitem.ID(handoverIDString(row.ID)), LeadOwner: handoverIDString(row.AssigneeMembershipID)})
		}
		return qerr
	})
	if err != nil {
		return nil, fmt.Errorf("tasks handover reads: tasks on others' leads: %w", err)
	}
	return out, nil
}
