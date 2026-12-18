package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// AssignmentHistoryRepository is the pgx/sqlc-backed implementation of
// [assignmenthistory.Repository]. Tenant-scoped. GUC bound from
// explicit tenantID per ADR 0062 (TDL canon).
type AssignmentHistoryRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewAssignmentHistoryRepository wires the repository.
func NewAssignmentHistoryRepository(pool *pgxpool.Pool, tx *pg.Transactor) *AssignmentHistoryRepository {
	return &AssignmentHistoryRepository{pool: pool, tx: tx, q: db.New(pool)}
}

// Add satisfies [assignmenthistory.Repository]. No events emitted from
// this aggregate per ADR 0060 — the parent CrmLead's AssignedEvent is
// the wire-side audit signal. The aggregate carries its own TenantID —
// the GUC is bound from e.TenantID() (TDL canon per ADR 0062).
func (r *AssignmentHistoryRepository) Add(ctx context.Context, e *assignmenthistory.Entry) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, e)
	}
	return r.tx.WithinTxPgxTenant(ctx, e.TenantID().String(), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, e)
	})
}

func (r *AssignmentHistoryRepository) addOnTx(ctx context.Context, tx pgx.Tx, e *assignmenthistory.Entry) error {
	q := r.q.WithTx(tx)
	id, err := uuid.Parse(e.ID().String())
	if err != nil {
		return fmt.Errorf("crm assignment_history repo: parse id %q: %w", e.ID(), err)
	}
	tid, err := uuid.Parse(e.TenantID().String())
	if err != nil {
		return fmt.Errorf("crm assignment_history repo: parse tenant id %q: %w", e.TenantID(), err)
	}
	lid, err := uuid.Parse(e.LeadID().String())
	if err != nil {
		return fmt.Errorf("crm assignment_history repo: parse lead id %q: %w", e.LeadID(), err)
	}
	assignee, err := uuid.Parse(e.AssigneeMembershipID())
	if err != nil {
		return fmt.Errorf("crm assignment_history repo: parse assignee %q: %w", e.AssigneeMembershipID(), err)
	}
	// a move made by platform staff names the operator and no member: exactly one is set (the table's CHECK)
	if err := q.InsertAssignmentHistory(ctx, db.InsertAssignmentHistoryParams{
		ID:                           pgconv.PgUUID(id),
		TenantID:                     pgconv.PgUUID(tid),
		LeadID:                       pgconv.PgUUID(lid),
		PreviousAssigneeMembershipID: uuidParamOpt(e.PreviousAssignee()),
		AssigneeMembershipID:         pgconv.PgUUID(assignee),
		AssignedByMembershipID:       uuidParamOpt(e.AssignedByMembershipID()),
		ActOperatorID:                uuidParamOpt(e.ActOperatorID()),
		Reason:                       e.Reason(),
		AssignedAt:                   pgconv.PgRequiredTimestamp(e.AssignedAt()),
		CreatedAt:                    pgconv.PgRequiredTimestamp(e.CreatedAt()),
		BatchID:                      uuidParamOpt(e.BatchID()),
	}); err != nil {
		return fmt.Errorf("crm assignment_history repo: insert: %w", err)
	}
	return nil
}

// GetByID satisfies [assignmenthistory.Repository]. Tenant-scoped read —
// GUC bound from the explicit tenantID parameter (TDL canon per ADR 0062).
func (r *AssignmentHistoryRepository) GetByID(ctx context.Context, tenantID tenant.ID, id assignmenthistory.ID) (*assignmenthistory.Entry, error) {
	hid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("crm assignment_history repo: parse id %q: %w", id, err)
	}
	var out *assignmenthistory.Entry
	err = r.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, err := q.GetAssignmentHistoryByID(ctx, pgconv.PgUUID(hid))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return assignmenthistory.ErrNotFound
			}
			return fmt.Errorf("crm assignment_history repo: get: %w", err)
		}
		out = rowToHistoryEntry(row)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListPageByLead satisfies [assignmenthistory.Repository]: one keyset page, newest first.
func (r *AssignmentHistoryRepository) ListPageByLead(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*assignmenthistory.Entry], error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return pagination.Page[*assignmenthistory.Entry]{}, fmt.Errorf("crm assignment_history repo: %w", err)
	}
	lid, err := pgconv.ParseUUID("lead id", leadID.String())
	if err != nil {
		return pagination.Page[*assignmenthistory.Entry]{}, fmt.Errorf("crm assignment_history repo: %w", err)
	}
	return pg.KeysetPage(ctx, r.tx, tenancy.ID(tenantID), pageSize, pagination.ListCrmAssignmentHistory,
		func(ctx context.Context, tx pgx.Tx, limit int32) ([]db.CrmAssignmentHistory, error) {
			return r.q.WithTx(tx).ListAssignmentHistoryPageByLead(ctx, db.ListAssignmentHistoryPageByLeadParams{
				TenantID: tid, LeadID: lid,
				CursorAssignedAt: pgconv.PgTimestamp(cursor.SortValue), CursorID: uuidParamOpt(cursor.ID), PageSize: limit,
			})
		},
		rowToHistoryEntry,
		func(e *assignmenthistory.Entry) pagination.Cursor {
			return pagination.Cursor{SortValue: e.AssignedAt(), ID: e.ID().String()}
		})
}

func rowToHistoryEntry(row db.CrmAssignmentHistory) *assignmenthistory.Entry {
	return assignmenthistory.UnmarshalFromDB(assignmenthistory.Snapshot{
		ID:                     assignmenthistory.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID:               tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		LeadID:                 crmlead.ID(pgconv.UUIDFromPg(row.LeadID).String()),
		PreviousAssignee:       uuidStringOrEmpty(row.PreviousAssigneeMembershipID),
		AssigneeMembershipID:   pgconv.UUIDFromPg(row.AssigneeMembershipID).String(),
		AssignedByMembershipID: uuidStringOrEmpty(row.AssignedByMembershipID),
		ActOperatorID:          uuidStringOrEmpty(row.ActOperatorID),
		Reason:                 row.Reason,
		AssignedAt:             pgconv.TimeFromPg(row.AssignedAt),
		CreatedAt:              pgconv.TimeFromPg(row.CreatedAt),
		BatchID:                uuidStringOrEmpty(row.BatchID),
	})
}

// AddMany satisfies [assignmenthistory.Repository]: the entries of tenantID in ONE INSERT ... SELECT FROM
// unnest (InsertAssignmentHistories), joining the transaction on ctx when there is one.
func (r *AssignmentHistoryRepository) AddMany(ctx context.Context, tenantID tenant.ID, es []*assignmenthistory.Entry) error {
	if len(es) == 0 {
		return nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return fmt.Errorf("crm assignment_history repo: %w", err)
	}
	p := db.InsertAssignmentHistoriesParams{TenantID: tid}
	for _, e := range es {
		if e.TenantID() != tenantID {
			return fmt.Errorf("crm assignment_history repo: an entry of %s in the batch of %s", e.TenantID(), tenantID)
		}
		id, err := pgconv.ParseUUID("id", e.ID().String())
		if err != nil {
			return fmt.Errorf("crm assignment_history repo: %w", err)
		}
		lid, err := pgconv.ParseUUID("lead id", e.LeadID().String())
		if err != nil {
			return fmt.Errorf("crm assignment_history repo: %w", err)
		}
		assignee, err := pgconv.ParseUUID("assignee", e.AssigneeMembershipID())
		if err != nil {
			return fmt.Errorf("crm assignment_history repo: %w", err)
		}
		p.Ids = append(p.Ids, id)
		p.LeadIds = append(p.LeadIds, lid)
		p.PreviousAssignees = append(p.PreviousAssignees, uuidParamOpt(e.PreviousAssignee()))
		p.Assignees = append(p.Assignees, assignee)
		p.AssignedBys = append(p.AssignedBys, uuidParamOpt(e.AssignedByMembershipID()))
		p.Reasons = append(p.Reasons, e.Reason())
		p.AssignedAts = append(p.AssignedAts, pgconv.PgRequiredTimestamp(e.AssignedAt()))
		p.CreatedAts = append(p.CreatedAts, pgconv.PgRequiredTimestamp(e.CreatedAt()))
		p.BatchIds = append(p.BatchIds, uuidParamOpt(e.BatchID()))
		p.ActOperatorIds = append(p.ActOperatorIds, uuidParamOpt(e.ActOperatorID()))
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		if err := r.q.WithTx(tx).InsertAssignmentHistories(ctx, p); err != nil {
			return fmt.Errorf("crm assignment_history repo: insert many: %w", err)
		}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID.String(), run)
}
