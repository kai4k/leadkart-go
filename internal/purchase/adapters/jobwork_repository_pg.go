package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
)

// JobWorkRepository is the pgx/sqlc-backed [jobwork.Repository].
type JobWorkRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewJobWorkRepository wires the repository.
func NewJobWorkRepository(pool *pgxpool.Pool, tx *pg.Transactor) *JobWorkRepository {
	return &JobWorkRepository{tx: tx, q: db.New(pool)}
}

var _ jobwork.Repository = (*JobWorkRepository)(nil)

// Add persists a new challan and drains its events; joins the surrounding transaction.
func (r *JobWorkRepository) Add(ctx context.Context, c *jobwork.Challan) error {
	return runInTx(ctx, r.tx, c.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		id, err := parseID("challan id", c.ID().String())
		if err != nil {
			return err
		}
		tid, err := parseID("tenant id", c.TenantID().String())
		if err != nil {
			return err
		}
		worker, err := parseID("job worker id", c.JobWorkerID())
		if err != nil {
			return err
		}
		by, err := parseID("created_by", c.CreatedBy().String())
		if err != nil {
			return err
		}
		lines, err := marshalJSON(c.Lines())
		if err != nil {
			return err
		}
		receipts, err := marshalJSON(c.Receipts())
		if err != nil {
			return err
		}
		seller, jobWorker, err := marshalParties(c.Parties())
		if err != nil {
			return err
		}
		if err := r.q.WithTx(tx).InsertJobworkChallan(ctx, db.InsertJobworkChallanParams{
			ID: pgconv.PgUUID(id), TenantID: pgconv.PgUUID(tid), NumberSeq: c.NumberSeq(), JobWorkerID: pgconv.PgUUID(worker),
			ChallanDate: pgconv.PgDate(c.ChallanDate()), Purpose: c.Purpose(), State: string(c.State()), Lines: lines, Receipts: receipts,
			TotalValuePaise: c.TotalValue(), Version: c.Version(), CreatedAt: pgconv.PgRequiredTimestamp(c.CreatedAt()),
			UpdatedAt: pgconv.PgRequiredTimestamp(c.UpdatedAt()), CreatedByMembershipID: pgconv.PgUUID(by), Seller: seller, JobWorker: jobWorker,
		}); err != nil {
			return fmt.Errorf("job work repo: insert: %w", err)
		}
		return drainEvents(ctx, tx, c.TenantID(), toAny(c.PullEvents()))
	})
}

// GetByID returns the challan or [jobwork.ErrNotFound].
func (r *JobWorkRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id jobwork.ID) (*jobwork.Challan, error) {
	var out *jobwork.Challan
	err := runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		uid, err := parseID("challan id", id.String())
		if err != nil {
			return err
		}
		row, err := r.q.WithTx(tx).GetJobworkChallanByID(ctx, pgconv.PgUUID(uid))
		if err != nil {
			return jobworkLookupErr(err)
		}
		out, err = rowToChallan(row)
		return err
	})
	return out, err
}

// UpdateByID row-locks the challan, runs mutator and persists the receipt history with its events.
func (r *JobWorkRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id jobwork.ID, mutator func(*jobwork.Challan) (bool, error)) error {
	uid, err := parseID("challan id", id.String())
	if err != nil {
		return err
	}
	return runInTxUpdate(ctx, r.tx, tenantID,
		func(ctx context.Context, tx pgx.Tx) (*jobwork.Challan, error) {
			row, lerr := r.q.WithTx(tx).GetJobworkChallanByIDForUpdate(ctx, pgconv.PgUUID(uid))
			if lerr != nil {
				return nil, jobworkLookupErr(lerr)
			}
			return rowToChallan(row)
		},
		mutator,
		func(ctx context.Context, tx pgx.Tx, c *jobwork.Challan) error {
			lines, perr := marshalJSON(c.Lines())
			if perr != nil {
				return perr
			}
			receipts, perr := marshalJSON(c.Receipts())
			if perr != nil {
				return perr
			}
			cancelled, cancelledBy, perr := cancellationColumns(c.Cancellation())
			if perr != nil {
				return perr
			}
			if perr := r.q.WithTx(tx).UpdateJobworkChallan(ctx, db.UpdateJobworkChallanParams{
				ID: pgconv.PgUUID(uid), State: string(c.State()), Lines: lines, Receipts: receipts, Version: c.Version(),
				UpdatedAt:   pgconv.PgRequiredTimestamp(c.UpdatedAt()),
				CancelledAt: cancelled, CancelReason: c.Cancellation().Reason, CancelledByMembershipID: cancelledBy,
			}); perr != nil {
				return fmt.Errorf("job work repo: update: %w", perr)
			}
			return drainEvents(ctx, tx, tenantID, toAny(c.PullEvents()))
		})
}

// cancellationColumns is who cancelled the challan and when; both NULL while it stands.
func cancellationColumns(c jobwork.Cancellation) (pgtype.Timestamptz, pgtype.UUID, error) {
	if c.At.IsZero() {
		return pgtype.Timestamptz{}, pgtype.UUID{}, nil
	}
	by, err := parseID("cancelled_by", c.By.String())
	if err != nil {
		return pgtype.Timestamptz{}, pgtype.UUID{}, err
	}
	return pgconv.PgRequiredTimestamp(c.At), pgconv.PgUUID(by), nil
}

func jobworkLookupErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return jobwork.ErrNotFound
	}
	return fmt.Errorf("job work repo: get: %w", err)
}

func rowToChallan(row db.PurchaseJobworkChallan) (*jobwork.Challan, error) {
	var lines []jobwork.Line
	if err := json.Unmarshal(row.Lines, &lines); err != nil {
		return nil, fmt.Errorf("job work repo: lines: %w", err)
	}
	var receipts []jobwork.Receipt
	if err := json.Unmarshal(row.Receipts, &receipts); err != nil {
		return nil, fmt.Errorf("job work repo: receipts: %w", err)
	}
	parties, err := partiesFrom(row.Seller, row.JobWorker)
	if err != nil {
		return nil, fmt.Errorf("job work repo: %w", err)
	}
	var cancellation jobwork.Cancellation
	if row.CancelledAt.Valid {
		cancellation = jobwork.Cancellation{At: pgconv.TimeFromPg(row.CancelledAt), Reason: row.CancelReason,
			By: memberid.ID(pgconv.UUIDFromPg(row.CancelledByMembershipID).String())}
	}
	return jobwork.UnmarshalFromDB(jobwork.Snapshot{Parties: parties,
		ID: jobwork.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		NumberSeq: row.NumberSeq, JobWorkerID: pgconv.UUIDFromPg(row.JobWorkerID).String(), ChallanDate: pgconv.TimeFromPgDate(row.ChallanDate),
		Purpose: row.Purpose, State: jobwork.State(row.State), Lines: lines, Receipts: receipts, TotalValue: row.TotalValuePaise,
		Version: row.Version, CreatedAt: pgconv.TimeFromPg(row.CreatedAt), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
		CreatedBy:    memberid.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
		Cancellation: cancellation,
	}), nil
}
