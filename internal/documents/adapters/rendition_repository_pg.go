// rendition_repository_pg.go — the archive of rendered documents (migration 20261230010001).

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
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// RenditionRepository is the pgx/sqlc-backed [rendition.Repository]. Every call runs tenant-scoped,
// so RLS gates the table.
type RenditionRepository struct {
	tx *pg.Transactor
}

// NewRenditionRepository wires the repository.
func NewRenditionRepository(tx *pg.Transactor) *RenditionRepository {
	if tx == nil {
		panic("adapters: NewRenditionRepository transactor required")
	}
	return &RenditionRepository{tx: tx}
}

var _ rendition.Repository = (*RenditionRepository)(nil)

// runInTx joins the transaction on ctx, else runs fn in a fresh tenant-scoped one (TxScopeTenant
// semantics: the GUC is bound from the explicit tenant id).
func (r *RenditionRepository) runInTx(ctx context.Context, tenantID tenant.ID, fn func(ctx context.Context, q *db.Queries) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, db.New(tx))
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, db.New(tx))
	})
}

// Add stores a rendition, or answers [rendition.ErrKeyTaken].
func (r *RenditionRepository) Add(ctx context.Context, x *rendition.Rendition) error {
	params, err := insertParams(x)
	if err != nil {
		return fmt.Errorf("rendition repo: %w", err)
	}
	return r.runInTx(ctx, x.TenantID(), func(ctx context.Context, q *db.Queries) error {
		n, err := q.InsertRendition(ctx, params)
		if err != nil {
			return fmt.Errorf("rendition repo: insert: %w", err)
		}
		if n == 0 {
			return rendition.ErrKeyTaken
		}
		return nil
	})
}

func insertParams(x *rendition.Rendition) (db.InsertRenditionParams, error) {
	key := x.Key()
	tid, err := uuid.Parse(x.TenantID().String())
	if err != nil {
		return db.InsertRenditionParams{}, fmt.Errorf("parse tenant id: %w", err)
	}
	id, err := uuid.Parse(x.ID().String())
	if err != nil {
		return db.InsertRenditionParams{}, fmt.Errorf("parse id: %w", err)
	}
	source, err := uuid.Parse(key.SourceID)
	if err != nil {
		return db.InsertRenditionParams{}, fmt.Errorf("parse source id: %w", err)
	}
	member, err := optionalUUID(x.Author().MembershipID.String())
	if err != nil {
		return db.InsertRenditionParams{}, err
	}
	operator, err := optionalUUID(x.Author().OperatorPersonID)
	if err != nil {
		return db.InsertRenditionParams{}, err
	}
	return db.InsertRenditionParams{
		TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(id), Kind: string(key.Kind), SourceID: pgconv.PgUUID(source),
		SourceVersion: int32(key.SourceVersion), //nolint:gosec // rendition.New bounds it to MaxInt32
		Variant:       string(key.Variant), ParamsKey: key.ParamsKey, Number: x.Number(),
		TemplateVersion: int32(x.TemplateVersion()), //nolint:gosec // a constant of the kind registry
		ObjectKey:       x.ObjectKey(), Sha256: x.SHA256(), SizeBytes: x.SizeBytes(),
		PageCount: int32(x.Pages()), //nolint:gosec // pages of one bounded PDF
		Trigger:   string(x.Trigger()), RenderedAt: pgconv.PgRequiredTimestamp(x.RenderedAt()),
		CreatedByMembershipID: pgconv.PgUUIDOrNull(member), CreatedByOperatorPersonID: pgconv.PgUUIDOrNull(operator),
	}, nil
}

// GetByKey answers the company's rendition of key or [rendition.ErrNotFound].
func (r *RenditionRepository) GetByKey(ctx context.Context, tenantID tenant.ID, key rendition.Key) (*rendition.Rendition, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("rendition repo: parse tenant id: %w", err)
	}
	source, err := uuid.Parse(key.SourceID)
	if err != nil {
		return nil, fmt.Errorf("rendition repo: parse source id: %w", err)
	}
	return r.one(ctx, tenantID, func(ctx context.Context, q *db.Queries) (db.DocumentsRendition, error) {
		return q.GetRenditionByKey(ctx, db.GetRenditionByKeyParams{
			TenantID: pgconv.PgUUID(tid), Kind: string(key.Kind), SourceID: pgconv.PgUUID(source),
			SourceVersion: int32(key.SourceVersion), //nolint:gosec // a source's version counter
			Variant:       string(key.Variant), ParamsKey: key.ParamsKey,
		})
	})
}

// GetByID answers the company's rendition of id or [rendition.ErrNotFound].
func (r *RenditionRepository) GetByID(ctx context.Context, tenantID tenant.ID, id rendition.ID) (*rendition.Rendition, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("rendition repo: parse tenant id: %w", err)
	}
	rid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("rendition repo: parse id: %w", err)
	}
	return r.one(ctx, tenantID, func(ctx context.Context, q *db.Queries) (db.DocumentsRendition, error) {
		return q.GetRenditionByID(ctx, db.GetRenditionByIDParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(rid)})
	})
}

func (r *RenditionRepository) one(ctx context.Context, tenantID tenant.ID, read func(context.Context, *db.Queries) (db.DocumentsRendition, error)) (*rendition.Rendition, error) {
	var out *rendition.Rendition
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		row, err := read(ctx, q)
		if errors.Is(err, pgx.ErrNoRows) {
			return rendition.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("rendition repo: get: %w", err)
		}
		out = rowToRendition(row)
		return nil
	})
	return out, err
}

func rowToRendition(row db.DocumentsRendition) *rendition.Rendition {
	var by rendition.Author
	if row.CreatedByMembershipID.Valid {
		by.MembershipID = membership.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String())
	}
	if row.CreatedByOperatorPersonID.Valid {
		by.OperatorPersonID = pgconv.UUIDFromPg(row.CreatedByOperatorPersonID).String()
	}
	return rendition.UnmarshalFromDB(rendition.Stored{
		ID:       rendition.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID: tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		Key: rendition.Key{
			Kind: kind.Slug(row.Kind), SourceID: pgconv.UUIDFromPg(row.SourceID).String(), SourceVersion: int64(row.SourceVersion),
			Variant: rendition.Variant(row.Variant), ParamsKey: row.ParamsKey,
		},
		Number: row.Number, TemplateVersion: int(row.TemplateVersion), SHA256: row.Sha256, SizeBytes: row.SizeBytes,
		Pages: int(row.PageCount), Trigger: rendition.Trigger(row.Trigger), Author: by, RenderedAt: pgconv.TimeFromPg(row.RenderedAt),
	})
}
