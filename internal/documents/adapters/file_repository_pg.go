// file_repository_pg.go — the uploaded letterhead images (migration 20261230010001).

package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/documents/adapters/db"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FileRepository is the pgx/sqlc-backed [file.Repository]. Every call runs tenant-scoped, so RLS
// gates the table.
type FileRepository struct {
	tx *pg.Transactor
}

// NewFileRepository wires the repository.
func NewFileRepository(tx *pg.Transactor) *FileRepository {
	if tx == nil {
		panic("adapters: NewFileRepository transactor required")
	}
	return &FileRepository{tx: tx}
}

var _ file.Repository = (*FileRepository)(nil)

// runInTx joins the transaction on ctx, else runs fn in a fresh tenant-scoped one (TxScopeTenant
// semantics: the GUC is bound from the explicit tenant id).
func (r *FileRepository) runInTx(ctx context.Context, tenantID tenant.ID, fn func(ctx context.Context, q *db.Queries) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, db.New(tx))
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, db.New(tx))
	})
}

func fileKey(tenantID tenant.ID, id file.ID) (uuid.UUID, uuid.UUID, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("file repo: parse tenant id: %w", err)
	}
	fid, err := uuid.Parse(id.String())
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("file repo: parse id: %w", err)
	}
	return tid, fid, nil
}

// optionalUUID is s as a uuid column, NULL when s is empty.
func optionalUUID(s string) (uuid.UUID, error) {
	if s == "" {
		return uuid.Nil, nil
	}
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, fmt.Errorf("parse author id: %w", err)
	}
	return id, nil
}

// Add stores a new file's record.
func (r *FileRepository) Add(ctx context.Context, f *file.File) error {
	tid, fid, err := fileKey(f.TenantID(), f.ID())
	if err != nil {
		return err
	}
	member, err := optionalUUID(f.Author().MembershipID.String())
	if err != nil {
		return fmt.Errorf("file repo: %w", err)
	}
	operator, err := optionalUUID(f.Author().OperatorPersonID)
	if err != nil {
		return fmt.Errorf("file repo: %w", err)
	}
	return r.runInTx(ctx, f.TenantID(), func(ctx context.Context, q *db.Queries) error {
		err := q.InsertFile(ctx, db.InsertFileParams{
			TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(fid), Purpose: string(f.Purpose()), ContentType: file.ContentType,
			SizeBytes: f.SizeBytes(), Width: int32(f.Width()), Height: int32(f.Height()), //nolint:gosec // bounded by file.MaxSide
			Sha256: f.SHA256(), ObjectKey: f.ObjectKey(), OriginalName: f.OriginalName(),
			CreatedByMembershipID: pgconv.PgUUIDOrNull(member), CreatedByOperatorPersonID: pgconv.PgUUIDOrNull(operator),
			CreatedAt: pgconv.PgRequiredTimestamp(f.CreatedAt()),
		})
		if err != nil {
			return fmt.Errorf("file repo: insert: %w", err)
		}
		return nil
	})
}

// GetByID answers the company's file or [file.ErrNotFound].
func (r *FileRepository) GetByID(ctx context.Context, tenantID tenant.ID, id file.ID) (*file.File, error) {
	tid, fid, err := fileKey(tenantID, id)
	if err != nil {
		return nil, err
	}
	var out *file.File
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		row, err := q.GetFile(ctx, db.GetFileParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(fid)})
		if errors.Is(err, pgx.ErrNoRows) {
			return file.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("file repo: get: %w", err)
		}
		out = rowToFile(row)
		return nil
	})
	return out, err
}

func rowToFile(row db.DocumentsFile) *file.File {
	var author file.Author
	if row.CreatedByMembershipID.Valid {
		author.MembershipID = membership.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String())
	}
	if row.CreatedByOperatorPersonID.Valid {
		author.OperatorPersonID = pgconv.UUIDFromPg(row.CreatedByOperatorPersonID).String()
	}
	return file.UnmarshalFromDB(file.Stored{
		ID: file.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		Purpose: file.Purpose(row.Purpose), SizeBytes: row.SizeBytes, Width: int(row.Width), Height: int(row.Height),
		SHA256: row.Sha256, OriginalName: row.OriginalName, Author: author, CreatedAt: pgconv.TimeFromPg(row.CreatedAt),
	})
}
