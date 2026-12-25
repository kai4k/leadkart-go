// Package adapters holds the documents module's outbound implementations (ADR 0091, 0097).
package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/adapters/db"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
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
func (r *FileRepository) runInTx(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context, q *db.Queries) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, db.New(tx))
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, db.New(tx))
	})
}

func fileKey(tenantID tenancy.ID, id file.ID) (uuid.UUID, uuid.UUID, error) {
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

// side is a pixel count as its column, NULL for a PDF.
func side(px int) *int32 {
	if px == 0 {
		return nil
	}
	v := int32(px) //nolint:gosec // bounded by file.EmployeeMaxSide
	return &v
}

// pixels is the column as a pixel count, 0 for NULL.
func pixels(v *int32) int {
	if v == nil {
		return 0
	}
	return int(*v)
}

// Add stores a new file.
func (r *FileRepository) Add(ctx context.Context, f *file.File, content []byte) error {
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
			TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(fid), Purpose: string(f.Purpose()), ContentType: f.ContentType(),
			SizeBytes: f.SizeBytes(), Width: side(f.Width()), Height: side(f.Height()),
			Sha256: f.SHA256(), Content: content, OriginalName: f.OriginalName(),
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
func (r *FileRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id file.ID) (*file.File, error) {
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

// GetContent answers the file's bytes or [file.ErrNotFound].
func (r *FileRepository) GetContent(ctx context.Context, tenantID tenancy.ID, id file.ID) ([]byte, error) {
	tid, fid, err := fileKey(tenantID, id)
	if err != nil {
		return nil, err
	}
	var out []byte
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		out, err = q.GetFileContent(ctx, db.GetFileContentParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(fid)})
		if errors.Is(err, pgx.ErrNoRows) {
			return file.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("file repo: content: %w", err)
		}
		return nil
	})
	return out, err
}

func rowToFile(row db.GetFileRow) *file.File {
	var author file.Author
	if row.CreatedByMembershipID.Valid {
		author.MembershipID = memberid.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String())
	}
	if row.CreatedByOperatorPersonID.Valid {
		author.OperatorPersonID = pgconv.UUIDFromPg(row.CreatedByOperatorPersonID).String()
	}
	return file.UnmarshalFromDB(file.Stored{
		ID: file.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		Purpose: file.Purpose(row.Purpose), ContentType: row.ContentType, SizeBytes: row.SizeBytes,
		Width: pixels(row.Width), Height: pixels(row.Height),
		SHA256: row.Sha256, OriginalName: row.OriginalName, Author: author, CreatedAt: pgconv.TimeFromPg(row.CreatedAt),
	})
}
