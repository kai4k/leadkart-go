// Package adapters is the Postgres storage of export requests (migration 20261231700001).
package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/exports/adapters/db"
	exportsjobs "github.com/leadkart/leadkart-go/internal/exports/app/jobs"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
	"github.com/leadkart/leadkart-go/internal/exports/integrationevents"
)

// ExportRequestRepository is the pgx/sqlc-backed [exportrequest.Repository]. Every call runs
// tenant-scoped, so RLS gates the table.
type ExportRequestRepository struct {
	tx *pg.Transactor
}

// NewExportRequestRepository wires the repository.
func NewExportRequestRepository(tx *pg.Transactor) *ExportRequestRepository {
	if tx == nil {
		panic("adapters: NewExportRequestRepository transactor required")
	}
	return &ExportRequestRepository{tx: tx}
}

var (
	_ exportrequest.Repository = (*ExportRequestRepository)(nil)
	_ exportsjobs.OldRequests  = (*ExportRequestRepository)(nil)
)

// runInTx joins the ambient transaction, else runs fn in a fresh tenant-scoped one (TxScopeTenant).
func (r *ExportRequestRepository) runInTx(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID, fn)
}

// Add stores a new request, or returns the identical pending one.
func (r *ExportRequestRepository) Add(ctx context.Context, e *exportrequest.ExportRequest) (exportrequest.ID, error) {
	tid, id, err := keys(e.TenantID(), e.ID())
	if err != nil {
		return "", err
	}
	member, err := uuid.Parse(e.MembershipID())
	if err != nil {
		return "", fmt.Errorf("export repo: parse membership id: %w", err)
	}
	out := e.ID()
	err = r.runInTx(ctx, e.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		q := db.New(tx)
		// one member's asks queue up here, so two concurrent ones cannot both pass the cap
		if err := q.LockMember(ctx, e.MembershipID()); err != nil {
			return fmt.Errorf("export repo: lock member: %w", err)
		}
		rows, err := q.ListPendingByMember(ctx, db.ListPendingByMemberParams{
			TenantID: pgconv.PgUUID(tid), MembershipID: pgconv.PgUUID(member),
		})
		if err != nil {
			return fmt.Errorf("export repo: list pending: %w", err)
		}
		pending := make([]*exportrequest.ExportRequest, len(rows))
		for i, row := range rows {
			pending[i] = rowToRequest(row)
		}
		existing, err := exportrequest.Admit(pending, e)
		if err != nil {
			return err
		}
		if existing != "" {
			out = existing
			return nil
		}
		spec := e.Spec()
		if err := q.InsertRequest(ctx, db.InsertRequestParams{
			TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(id), MembershipID: pgconv.PgUUID(member),
			Route: spec.Route, Name: spec.Name, Format: spec.Format, Query: spec.Query, Claims: e.Claims(),
			Status: string(e.Status()), CreatedAt: pgconv.PgRequiredTimestamp(e.CreatedAt()),
		}); err != nil {
			return fmt.Errorf("export repo: insert: %w", err)
		}
		return publish(ctx, tx, tid, e)
	})
	if err != nil {
		return "", err
	}
	return out, nil
}

// GetByID answers the company's request or [exportrequest.ErrNotFound].
func (r *ExportRequestRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id exportrequest.ID) (*exportrequest.ExportRequest, error) {
	tid, eid, err := keys(tenantID, id)
	if err != nil {
		return nil, err
	}
	var out *exportrequest.ExportRequest
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		row, err := db.New(tx).GetRequest(ctx, db.GetRequestParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(eid)})
		if errors.Is(err, pgx.ErrNoRows) {
			return exportrequest.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("export repo: get: %w", err)
		}
		out = rowToRequest(row)
		return nil
	})
	return out, err
}

// UpdateByID applies fn to the locked request, stores the result and publishes its events.
func (r *ExportRequestRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id exportrequest.ID, fn func(*exportrequest.ExportRequest) error) error {
	tid, eid, err := keys(tenantID, id)
	if err != nil {
		return err
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := db.New(tx)
		row, err := q.GetRequestForUpdate(ctx, db.GetRequestForUpdateParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(eid)})
		if errors.Is(err, pgx.ErrNoRows) {
			return exportrequest.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("export repo: get for update: %w", err)
		}
		e := rowToRequest(row)
		if err := fn(e); err != nil {
			return err
		}
		if err := q.FinishRequest(ctx, db.FinishRequestParams{
			TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(eid), Status: string(e.Status()),
			RowCount: int32(e.RowCount()), //nolint:gosec // bounded by the export row caps
			FileName: e.FileName(), ObjectKey: e.ObjectKey(), ReadyAt: pgconv.PgTimestamp(e.ReadyAt()),
		}); err != nil {
			return fmt.Errorf("export repo: finish: %w", err)
		}
		return publish(ctx, tx, tid, e)
	})
}

// ListTenantsBefore answers the companies with a request older than before, under platform scope.
func (r *ExportRequestRepository) ListTenantsBefore(ctx context.Context, before time.Time) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		ids, err := db.New(tx).ListTenantsWithRequestsBefore(ctx, pgconv.PgRequiredTimestamp(before))
		if err != nil {
			return fmt.Errorf("export purge: list tenants: %w", err)
		}
		for _, id := range ids {
			out = append(out, pgconv.UUIDFromPg(id))
		}
		return nil
	})
	return out, err
}

// DeleteBefore removes one company's requests created before rowsBefore, with their files, and the
// files of requests ready before filesBefore.
func (r *ExportRequestRepository) DeleteBefore(ctx context.Context, tenantID uuid.UUID, rowsBefore, filesBefore time.Time) error {
	return r.runInTx(ctx, tenancy.ID(tenantID.String()), func(ctx context.Context, tx pgx.Tx) error {
		if err := db.New(tx).DeleteExportFilesDue(ctx, db.DeleteExportFilesDueParams{
			TenantID:   pgconv.PgUUID(tenantID),
			RowsBefore: pgconv.PgRequiredTimestamp(rowsBefore), FilesBefore: pgconv.PgTimestamp(filesBefore),
		}); err != nil {
			return fmt.Errorf("export purge: delete files: %w", err)
		}
		if err := db.New(tx).DeleteRequestsBefore(ctx, db.DeleteRequestsBeforeParams{
			TenantID: pgconv.PgUUID(tenantID), Before: pgconv.PgRequiredTimestamp(rowsBefore),
		}); err != nil {
			return fmt.Errorf("export purge: delete: %w", err)
		}
		return nil
	})
}

func publish(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, e *exportrequest.ExportRequest) error {
	var events []integrationevents.Event
	for _, d := range e.PullEvents() {
		event, err := integrationevents.FromDomainEvent(d)
		if err != nil {
			return fmt.Errorf("export repo: %w", err)
		}
		events = append(events, event)
	}
	if err := messaging.PublishOutbox(ctx, tx, integrationevents.Topic, tenantID, events); err != nil {
		return fmt.Errorf("export repo: publish: %w", err)
	}
	return nil
}

func keys(tenantID tenancy.ID, id exportrequest.ID) (uuid.UUID, uuid.UUID, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("export repo: parse tenant id: %w", err)
	}
	eid, err := uuid.Parse(id.String())
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("export repo: parse id: %w", err)
	}
	return tid, eid, nil
}

func rowToRequest(row db.ExportsRequest) *exportrequest.ExportRequest {
	return exportrequest.UnmarshalExportRequestFromDB(exportrequest.Snapshot{
		ID:           exportrequest.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID:     tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		MembershipID: pgconv.UUIDFromPg(row.MembershipID).String(),
		Spec:         exportrequest.Spec{Route: row.Route, Name: row.Name, Format: row.Format, Query: row.Query},
		Claims:       row.Claims,
		Status:       exportrequest.Status(row.Status),
		RowCount:     int(row.RowCount),
		FileName:     row.FileName,
		ObjectKey:    row.ObjectKey,
		CreatedAt:    pgconv.TimeFromPg(row.CreatedAt),
		ReadyAt:      pgconv.TimeFromPg(row.ReadyAt),
	})
}
