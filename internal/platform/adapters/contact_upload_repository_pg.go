package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// ContactUploadRepository is the pgx/sqlc implementation of [contactupload.Repository]. Platform-only table; every write runs
// under TxScopePlatform and joins the transaction in ctx.
type ContactUploadRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewContactUploadRepository wires the repository.
func NewContactUploadRepository(pool *pgxpool.Pool, tx *pg.Transactor) *ContactUploadRepository {
	return &ContactUploadRepository{tx: tx, q: db.New(pool)}
}

var _ contactupload.Repository = (*ContactUploadRepository)(nil)

// runInTx runs fn on the unit of work in ctx, or in a platform-scoped transaction of its own.
func (r *ContactUploadRepository) runInTx(ctx context.Context, fn func(ctx context.Context, q *db.Queries) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, r.q.WithTx(tx))
	}
	return r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error { return fn(ctx, r.q.WithTx(tx)) })
}

// Add satisfies [contactupload.Repository].
func (r *ContactUploadRepository) Add(ctx context.Context, u *contactupload.Upload) error {
	id, err := uuid.Parse(u.ID().String())
	if err != nil {
		return fmt.Errorf("contact upload repo: parse id: %w", err)
	}
	by, err := uuid.Parse(u.UploadedBy().String())
	if err != nil {
		return fmt.Errorf("contact upload repo: parse uploader: %w", err)
	}
	body := func(ctx context.Context, q *db.Queries) error {
		if err := q.InsertContactUpload(ctx, db.InsertContactUploadParams{
			ID: pgconv.PgUUID(id), FileName: u.FileName(), RowCount: int32(u.Rows()), CreatedCount: int32(u.Created()), //nolint:gosec // G115: a chunk holds at most 500 rows
			UploadedByMembershipID: pgconv.PgUUID(by), UploadedAt: pgconv.PgRequiredTimestamp(u.UploadedAt()),
		}); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("contact upload repo: insert: %w", contactupload.ErrExists)
			}
			return fmt.Errorf("contact upload repo: insert: %w", err)
		}
		return nil
	}
	return r.runInTx(ctx, body)
}

// UpdateByID satisfies [contactupload.Repository]: the row is locked FOR UPDATE, so two chunks or two approvals of one upload queue.
func (r *ContactUploadRepository) UpdateByID(ctx context.Context, id contactupload.ID, updateFn func(*contactupload.Upload) (bool, error)) error {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return fmt.Errorf("contact upload repo: parse id %q: %w", id, err)
	}
	body := func(ctx context.Context, q *db.Queries) error {
		row, err := q.GetContactUploadByIDForUpdate(ctx, pgconv.PgUUID(uid))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return contactupload.ErrNotFound
			}
			return fmt.Errorf("contact upload repo: get for update: %w", err)
		}
		u := uploadFromRow(row)
		persist, err := updateFn(u)
		if err != nil || !persist {
			return err
		}
		p := db.UpdateContactUploadParams{ID: pgconv.PgUUID(uid), RowCount: int32(u.Rows()), CreatedCount: int32(u.Created())} //nolint:gosec // G115: bounded by the import
		if a := u.Approval(); a != nil {
			by, err := uuid.Parse(a.By.String())
			if err != nil {
				return fmt.Errorf("contact upload repo: parse approver: %w", err)
			}
			tier, reason := string(a.Tier), a.Reason
			p.ApprovalTier, p.ApprovalReason = &tier, &reason
			if a.SaleLimit != nil {
				v := int32(*a.SaleLimit) //nolint:gosec // G115: 1 to 50, checked by the aggregate
				p.ApprovalSaleLimit = &v
			}
			p.ApprovalPriceOverridePaisa, p.ApprovalBasePricePaisa = a.PriceOverridePaisa, &a.BasePricePaisa
			p.ApprovedByMembershipID, p.ApprovedAt = pgconv.PgUUID(by), pgconv.PgRequiredTimestamp(a.At)
		}
		if err := q.UpdateContactUpload(ctx, p); err != nil {
			return fmt.Errorf("contact upload repo: update: %w", err)
		}
		return nil
	}
	return r.runInTx(ctx, body)
}

// GetByID satisfies [contactupload.Repository].
func (r *ContactUploadRepository) GetByID(ctx context.Context, id contactupload.ID) (*contactupload.Upload, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("contact upload repo: parse id %q: %w", id, err)
	}
	var u *contactupload.Upload
	err = r.runInTx(ctx, func(ctx context.Context, q *db.Queries) error {
		row, err := q.GetContactUploadByID(ctx, pgconv.PgUUID(uid))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return contactupload.ErrNotFound
			}
			return fmt.Errorf("contact upload repo: get: %w", err)
		}
		u = uploadFromRow(row)
		return nil
	})
	return u, err
}

// uploadFromRow maps a row to the aggregate.
func uploadFromRow(row db.PlatformContactUpload) *contactupload.Upload {
	s := contactupload.Snapshot{
		ID: contactupload.ID(pgconv.UUIDFromPg(row.ID).String()), FileName: row.FileName,
		UploadedBy: unverifiedcontact.MembershipID(pgconv.UUIDFromPg(row.UploadedByMembershipID).String()),
		UploadedAt: pgconv.TimeFromPg(row.UploadedAt), Rows: int(row.RowCount), Created: int(row.CreatedCount),
	}
	if row.ApprovalTier != nil {
		a := &contactupload.Approval{
			Tier: platformlead.Tier(*row.ApprovalTier), PriceOverridePaisa: row.ApprovalPriceOverridePaisa,
			By: unverifiedcontact.MembershipID(pgconv.UUIDFromPg(row.ApprovedByMembershipID).String()), At: pgconv.TimeFromPg(row.ApprovedAt),
		}
		if row.ApprovalReason != nil {
			a.Reason = *row.ApprovalReason
		}
		if row.ApprovalSaleLimit != nil {
			v := int(*row.ApprovalSaleLimit)
			a.SaleLimit = &v
		}
		if row.ApprovalBasePricePaisa != nil {
			a.BasePricePaisa = *row.ApprovalBasePricePaisa
		}
		s.Approval = a
	}
	return contactupload.UnmarshalFromDB(s)
}
