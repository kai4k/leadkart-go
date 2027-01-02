package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters/db"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/integrationevents"
)

// ConsignmentNoteRepository is the pgx/sqlc-backed [consignmentnote.Repository].
// Tenant-scoped — every read + write binds app.tenant_id via the transactor so
// RLS gates the table. Domain↔row mapping lives here; *db.Queries hold the SQL.
type ConsignmentNoteRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewConsignmentNoteRepository wires the repository.
func NewConsignmentNoteRepository(pool *pgxpool.Pool, tx *pg.Transactor) *ConsignmentNoteRepository {
	return &ConsignmentNoteRepository{pool: pool, tx: tx, q: db.New(pool)}
}

var _ consignmentnote.Repository = (*ConsignmentNoteRepository)(nil)

// Add persists a new pending note + drains its events, under tenant scope.
// Joins a surrounding UoW tx when ctx carries one. A UNIQUE(tenant_id,
// order_id) 23505 maps to [consignmentnote.ErrAlreadyExistsForOrder].
func (r *ConsignmentNoteRepository) Add(ctx context.Context, cn *consignmentnote.ConsignmentNote) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, cn)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(cn.TenantID()), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, cn)
	})
}

func (r *ConsignmentNoteRepository) addOnTx(ctx context.Context, tx pgx.Tx, cn *consignmentnote.ConsignmentNote) error {
	q := r.q.WithTx(tx)
	if err := insertConsignmentNoteRow(ctx, q, cn); err != nil {
		return err
	}
	return drainConsignmentNoteEvents(ctx, tx, cn)
}

// GetByID returns the note or [consignmentnote.ErrNotFound], tenant-scoped.
func (r *ConsignmentNoteRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id consignmentnote.ID) (*consignmentnote.ConsignmentNote, error) {
	return r.getBy(ctx, tenantID, func(ctx context.Context, q *db.Queries) (db.DispatchConsignmentNote, error) {
		uid, err := uuid.Parse(id.String())
		if err != nil {
			return db.DispatchConsignmentNote{}, fmt.Errorf("consignment note repo: parse id %q: %w", id, err)
		}
		return q.GetConsignmentNoteByID(ctx, pgconv.PgUUID(uid))
	})
}

// GetByOrderID returns the (zero or one) note for an order, tenant-scoped.
func (r *ConsignmentNoteRepository) GetByOrderID(ctx context.Context, tenantID tenancy.ID, orderID consignmentnote.OrderID) (*consignmentnote.ConsignmentNote, error) {
	return r.getBy(ctx, tenantID, func(ctx context.Context, q *db.Queries) (db.DispatchConsignmentNote, error) {
		oid, err := uuid.Parse(orderID.String())
		if err != nil {
			return db.DispatchConsignmentNote{}, fmt.Errorf("consignment note repo: parse order_id %q: %w", orderID, err)
		}
		return q.GetConsignmentNoteByOrderID(ctx, pgconv.PgUUID(oid))
	})
}

// getBy runs a single-row lookup under tenant scope, joining a surrounding tx
// when present, and translates pgx.ErrNoRows to ErrNotFound.
func (r *ConsignmentNoteRepository) getBy(
	ctx context.Context,
	tenantID tenancy.ID,
	query func(context.Context, *db.Queries) (db.DispatchConsignmentNote, error),
) (*consignmentnote.ConsignmentNote, error) {
	run := func(ctx context.Context, tx pgx.Tx) (*consignmentnote.ConsignmentNote, error) {
		row, err := query(ctx, r.q.WithTx(tx))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, consignmentnote.ErrNotFound
			}
			return nil, fmt.Errorf("consignment note repo: get: %w", err)
		}
		return rowToConsignmentNote(row), nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	var out *consignmentnote.ConsignmentNote
	err := r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		got, err := run(ctx, tx)
		out = got
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateByID runs the UpdateFn (TDL) under one tenant-scoped tx: row-lock the
// note, mutate, persist state (if shouldPersist), drain events. Joins a
// surrounding UoW tx when ctx carries one.
func (r *ConsignmentNoteRepository) UpdateByID(
	ctx context.Context,
	tenantID tenancy.ID,
	id consignmentnote.ID,
	mutator func(*consignmentnote.ConsignmentNote) (bool, error),
) error {
	run := func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		uid, err := uuid.Parse(id.String())
		if err != nil {
			return fmt.Errorf("consignment note repo: parse id %q: %w", id, err)
		}
		row, err := q.GetConsignmentNoteByIDForUpdate(ctx, pgconv.PgUUID(uid))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return consignmentnote.ErrNotFound
			}
			return fmt.Errorf("consignment note repo: get for update: %w", err)
		}
		cn := rowToConsignmentNote(row)
		shouldPersist, err := mutator(cn)
		if err != nil {
			return err
		}
		if !shouldPersist {
			return nil
		}
		if err := updateConsignmentNoteRow(ctx, q, cn); err != nil {
			return err
		}
		return drainConsignmentNoteEvents(ctx, tx, cn)
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), run)
}

// ----- Mappers --------------------------------------------------------------

func insertConsignmentNoteRow(ctx context.Context, q *db.Queries, cn *consignmentnote.ConsignmentNote) error {
	id, err := uuid.Parse(cn.ID().String())
	if err != nil {
		return fmt.Errorf("consignment note repo: parse id: %w", err)
	}
	tid, err := uuid.Parse(cn.TenantID().String())
	if err != nil {
		return fmt.Errorf("consignment note repo: parse tenant_id: %w", err)
	}
	oid, err := uuid.Parse(cn.OrderID().String())
	if err != nil {
		return fmt.Errorf("consignment note repo: parse order_id: %w", err)
	}
	createdBy, err := uuid.Parse(cn.CreatedByMembershipID().String())
	if err != nil {
		return fmt.Errorf("consignment note repo: parse created_by: %w", err)
	}
	lead, err := uuid.Parse(cn.CustomerLeadID().String())
	if err != nil {
		return fmt.Errorf("consignment note repo: parse customer_lead_id: %w", err)
	}
	err = q.InsertConsignmentNote(ctx, db.InsertConsignmentNoteParams{
		ID:                    pgconv.PgUUID(id),
		TenantID:              pgconv.PgUUID(tid),
		OrderID:               pgconv.PgUUID(oid),
		Status:                cn.Status().String(),
		CarrierName:           cn.CarrierName(),
		DocketNumber:          cn.DocketNumber(),
		BoxCount:              cn.BoxCount(),
		WeightGrams:           cn.WeightGrams(),
		ExpectedDeliveryAt:    pgconv.PgTimestampPtr(cn.ExpectedDeliveryAt()),
		DispatchedAt:          pgconv.PgTimestampPtr(cn.DispatchedAt()),
		InTransitAt:           pgconv.PgTimestampPtr(cn.InTransitAt()),
		DeliveredAt:           pgconv.PgTimestampPtr(cn.DeliveredAt()),
		FailedAt:              pgconv.PgTimestampPtr(cn.FailedAt()),
		FailureReason:         cn.FailureReason(),
		CreatedAt:             pgconv.PgRequiredTimestamp(cn.CreatedAt()),
		CreatedByMembershipID: pgconv.PgUUID(createdBy),
		CustomerLeadID:        pgconv.PgUUID(lead),
		PackedAt:              pgconv.PgRequiredTimestamp(cn.PackedAt()),
		WithdrawnAt:           pgconv.PgTimestampPtr(cn.WithdrawnAt()),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return consignmentnote.ErrAlreadyExistsForOrder
		}
		return fmt.Errorf("consignment note repo: insert: %w", err)
	}
	return nil
}

func updateConsignmentNoteRow(ctx context.Context, q *db.Queries, cn *consignmentnote.ConsignmentNote) error {
	id, err := uuid.Parse(cn.ID().String())
	if err != nil {
		return fmt.Errorf("consignment note repo: parse id: %w", err)
	}
	attempt, err := nullableUUID("dispatch_attempt_id", cn.DispatchAttemptID())
	if err != nil {
		return err
	}
	requestedBy, err := nullableUUID("dispatch_requested_by", cn.DispatchRequestedBy().String())
	if err != nil {
		return err
	}
	pending, err := pendingRepackParams(cn.PendingRepack())
	if err != nil {
		return err
	}
	params := db.UpdateConsignmentNoteStateParams{
		ID:                              pgconv.PgUUID(id),
		Status:                          cn.Status().String(),
		DocketNumber:                    cn.DocketNumber(),
		DispatchedAt:                    pgconv.PgTimestampPtr(cn.DispatchedAt()),
		InTransitAt:                     pgconv.PgTimestampPtr(cn.InTransitAt()),
		DeliveredAt:                     pgconv.PgTimestampPtr(cn.DeliveredAt()),
		FailedAt:                        pgconv.PgTimestampPtr(cn.FailedAt()),
		FailureReason:                   cn.FailureReason(),
		DispatchAttemptID:               attempt,
		DispatchRequestedAt:             pgconv.PgTimestampPtr(cn.DispatchRequestedAt()),
		DispatchRequestedBy:             requestedBy,
		DispatchFailureCode:             cn.DispatchFailureCode().String(),
		DispatchFailedAt:                pgconv.PgTimestampPtr(cn.DispatchFailedAt()),
		CarrierName:                     cn.CarrierName(),
		BoxCount:                        cn.BoxCount(),
		WeightGrams:                     cn.WeightGrams(),
		ExpectedDeliveryAt:              pgconv.PgTimestampPtr(cn.ExpectedDeliveryAt()),
		PackedAt:                        pgconv.PgRequiredTimestamp(cn.PackedAt()),
		WithdrawnAt:                     pgconv.PgTimestampPtr(cn.WithdrawnAt()),
		PendingRepackPackedAt:           pending.packedAt,
		PendingRepackCarrierName:        pending.carrierName,
		PendingRepackBoxCount:           pending.boxCount,
		PendingRepackWeightGrams:        pending.weightGrams,
		PendingRepackExpectedDeliveryAt: pending.expectedDeliveryAt,
		PendingRepackByMembershipID:     pending.by,
		CorrectionReason:                cn.CorrectionReason(),
	}
	if err := setEwayParams(&params, cn.EwayBill()); err != nil {
		return err
	}
	err = q.UpdateConsignmentNoteState(ctx, params)
	if err != nil {
		return fmt.Errorf("consignment note repo: update: %w", err)
	}
	return nil
}

func rowToConsignmentNote(row db.DispatchConsignmentNote) *consignmentnote.ConsignmentNote {
	return consignmentnote.UnmarshalFromDB(consignmentnote.Snapshot{
		ID:                    consignmentnote.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID:              tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		OrderID:               consignmentnote.OrderID(pgconv.UUIDFromPg(row.OrderID).String()),
		CustomerLeadID:        consignmentnote.LeadID(pgconv.UUIDFromPg(row.CustomerLeadID).String()),
		Status:                consignmentnote.Status(row.Status),
		CarrierName:           row.CarrierName,
		DocketNumber:          row.DocketNumber,
		BoxCount:              row.BoxCount,
		WeightGrams:           row.WeightGrams,
		ExpectedDeliveryAt:    pgconv.TimePtrFromPg(row.ExpectedDeliveryAt),
		DispatchedAt:          pgconv.TimePtrFromPg(row.DispatchedAt),
		InTransitAt:           pgconv.TimePtrFromPg(row.InTransitAt),
		DeliveredAt:           pgconv.TimePtrFromPg(row.DeliveredAt),
		FailedAt:              pgconv.TimePtrFromPg(row.FailedAt),
		FailureReason:         row.FailureReason,
		CorrectionReason:      row.CorrectionReason,
		CreatedAt:             pgconv.TimeFromPg(row.CreatedAt),
		Version:               row.Version,
		CreatedByMembershipID: memberid.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
		DispatchAttemptID:     optionalUUIDString(row.DispatchAttemptID),
		DispatchRequestedAt:   pgconv.TimePtrFromPg(row.DispatchRequestedAt),
		DispatchRequestedBy:   memberid.ID(optionalUUIDString(row.DispatchRequestedBy)),
		DispatchFailureCode:   consignmentnote.FailureCode(row.DispatchFailureCode),
		DispatchFailedAt:      pgconv.TimePtrFromPg(row.DispatchFailedAt),
		PackedAt:              pgconv.TimeFromPg(row.PackedAt),
		WithdrawnAt:           pgconv.TimePtrFromPg(row.WithdrawnAt),
		PendingRepack:         pendingRepackOf(row),
		InvoiceNumber:         deref(row.InvoiceNumber),
		EwayValuePaise:        deref(row.EwayValuePaise),
		EwayBill:              ewayBillOf(row),
	})
}

// drainConsignmentNoteEvents maps the aggregate's domain events to integration
// events and writes them to the outbox in the same tx. The pure-domain mapper
// leaves DocketNumber (Dispatched) + Reason (Failed) blank because those live
// on the aggregate, not the StatusChanged event — enrich them here.
func drainConsignmentNoteEvents(ctx context.Context, tx pgx.Tx, cn *consignmentnote.ConsignmentNote) error {
	evs := cn.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	tid, err := uuid.Parse(cn.TenantID().String())
	if err != nil {
		return fmt.Errorf("consignment note repo: parse tenant_id for outbox: %w", err)
	}
	mapped := make([]integrationevents.Event, 0, len(evs))
	for _, e := range evs {
		ie, err := integrationevents.FromDomainEvent(e)
		if err != nil {
			return fmt.Errorf("consignment note repo: map event: %w", err)
		}
		switch v := ie.(type) {
		case integrationevents.ConsignmentNoteDispatchedV1:
			v.DocketNumber = cn.DocketNumber()
			attempt, err := uuid.Parse(cn.DispatchAttemptID())
			if err != nil {
				return fmt.Errorf("consignment note repo: parse attempt id for outbox: %w", err)
			}
			v.AttemptID = attempt
			ie = v
		case integrationevents.ConsignmentNoteFailedV1:
			v.Reason = cn.FailureReason()
			ie = v
		}
		mapped = append(mapped, ie)
	}
	return writeOutboxEvents(ctx, tx, tid, mapped)
}

// ----- helpers --------------------------------------------------------------

// nullableUUID is a uuid column that is NULL until a dispatch attempt exists: "" is NULL.
func nullableUUID(name, s string) (pgtype.UUID, error) {
	if s == "" {
		return pgtype.UUID{}, nil
	}
	u, err := uuid.Parse(s)
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("consignment note repo: parse %s: %w", name, err)
	}
	return pgconv.PgUUID(u), nil
}

// optionalUUIDString is the text of a nullable uuid column: "" for NULL.
func optionalUUIDString(p pgtype.UUID) string {
	if !p.Valid {
		return ""
	}
	return pgconv.UUIDFromPg(p).String()
}

// isUniqueViolation reports whether err is a Postgres 23505. The only unique
// business constraint on consignment_notes is (tenant_id, order_id); a PK
// collision is an impossible UUIDv7 clash, so callers map 23505 to the
// order-duplicate sentinel.
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	return pgErr.Code == pg.SQLStateUniqueViolation
}

// pendingRepackColumns are a note's pending_repack_* columns: all NULL when no pack is recorded.
type pendingRepackColumns struct {
	packedAt, expectedDeliveryAt pgtype.Timestamptz
	carrierName                  *string
	boxCount                     *int32
	weightGrams                  *int64
	by                           pgtype.UUID
}

// pendingRepackParams maps a pack recorded on the note (T8 re-review 2) to its columns.
func pendingRepackParams(p *consignmentnote.Repack) (pendingRepackColumns, error) {
	if p == nil {
		return pendingRepackColumns{}, nil
	}
	by, err := pgconv.ParseUUID("pending repack by", p.By.String())
	if err != nil {
		return pendingRepackColumns{}, fmt.Errorf("consignment note repo: %w", err)
	}
	carrier, boxes, weight := p.CarrierName, p.BoxCount, p.WeightGrams
	return pendingRepackColumns{
		packedAt: pgconv.PgRequiredTimestamp(p.PackedAt), expectedDeliveryAt: pgconv.PgTimestampPtr(p.ExpectedDeliveryAt),
		carrierName: &carrier, boxCount: &boxes, weightGrams: &weight, by: by,
	}, nil
}

// pendingRepackOf reads a pack recorded on the note; nil when the columns are NULL (the CHECK keeps them together).
func pendingRepackOf(row db.DispatchConsignmentNote) *consignmentnote.Repack {
	if !row.PendingRepackPackedAt.Valid || row.PendingRepackCarrierName == nil || row.PendingRepackBoxCount == nil || row.PendingRepackWeightGrams == nil {
		return nil
	}
	return &consignmentnote.Repack{
		CarrierName: *row.PendingRepackCarrierName, BoxCount: *row.PendingRepackBoxCount, WeightGrams: *row.PendingRepackWeightGrams,
		ExpectedDeliveryAt: pgconv.TimePtrFromPg(row.PendingRepackExpectedDeliveryAt), PackedAt: pgconv.TimeFromPg(row.PendingRepackPackedAt),
		By: memberid.ID(optionalUUIDString(row.PendingRepackByMembershipID)),
	}
}
