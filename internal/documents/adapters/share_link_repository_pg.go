// share_link_repository_pg.go — the expiring links to archived documents (migration 20261230010001).

package adapters

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/documents/adapters/db"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ShareLinkRepository is the pgx/sqlc-backed [sharelink.Repository].
type ShareLinkRepository struct {
	tx *pg.Transactor
}

// NewShareLinkRepository wires the repository.
func NewShareLinkRepository(tx *pg.Transactor) *ShareLinkRepository {
	if tx == nil {
		panic("adapters: NewShareLinkRepository transactor required")
	}
	return &ShareLinkRepository{tx: tx}
}

var _ sharelink.Repository = (*ShareLinkRepository)(nil)

// runInTx joins the transaction on ctx, else runs fn in a fresh tenant-scoped one (TxScopeTenant).
func (r *ShareLinkRepository) runInTx(ctx context.Context, tenantID tenant.ID, fn func(ctx context.Context, q *db.Queries) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, db.New(tx))
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, db.New(tx))
	})
}

// Add stores a link.
func (r *ShareLinkRepository) Add(ctx context.Context, l *sharelink.ShareLink) error {
	params, err := shareLinkInsert(l)
	if err != nil {
		return fmt.Errorf("share link repo: %w", err)
	}
	return r.runInTx(ctx, l.TenantID(), func(ctx context.Context, q *db.Queries) error {
		if err := q.InsertShareLink(ctx, params); err != nil {
			return fmt.Errorf("share link repo: insert: %w", err)
		}
		return nil
	})
}

func shareLinkInsert(l *sharelink.ShareLink) (db.InsertShareLinkParams, error) {
	ids, err := shareLinkIDs(l.TenantID().String(), l.ID().String(), l.RenditionID().String(), l.SourceID())
	if err != nil {
		return db.InsertShareLinkParams{}, err
	}
	member, operator, err := authorColumns(l.CreatedBy())
	if err != nil {
		return db.InsertShareLinkParams{}, err
	}
	hash := l.TokenHash()
	return db.InsertShareLinkParams{
		TenantID: ids[0], ID: ids[1], RenditionID: ids[2], Variant: string(l.Variant()), Kind: string(l.Kind()), SourceID: ids[3], TokenSha256: hash[:],
		ExpiresAt: pgconv.PgRequiredTimestamp(l.ExpiresAt()), CreatedAt: pgconv.PgRequiredTimestamp(l.CreatedAt()),
		CreatedByMembershipID: member, CreatedByOperatorPersonID: operator,
	}, nil
}

func shareLinkIDs(raw ...string) ([]pgtype.UUID, error) {
	out := make([]pgtype.UUID, len(raw))
	for i, s := range raw {
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("parse id: %w", err)
		}
		out[i] = pgconv.PgUUID(id)
	}
	return out, nil
}

func authorColumns(a sharelink.Author) (member, operator pgtype.UUID, err error) {
	m, err := optionalUUID(a.MembershipID.String())
	if err != nil {
		return member, operator, err
	}
	o, err := optionalUUID(a.OperatorPersonID)
	if err != nil {
		return member, operator, err
	}
	return pgconv.PgUUIDOrNull(m), pgconv.PgUUIDOrNull(o), nil
}

// GetByID answers the company's link of id or [sharelink.ErrNotFound].
func (r *ShareLinkRepository) GetByID(ctx context.Context, tenantID tenant.ID, id sharelink.ID) (*sharelink.ShareLink, error) {
	ids, err := shareLinkIDs(tenantID.String(), id.String())
	if err != nil {
		return nil, fmt.Errorf("share link repo: %w", err)
	}
	var out *sharelink.ShareLink
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		row, err := q.GetShareLinkByID(ctx, db.GetShareLinkByIDParams{TenantID: ids[0], ID: ids[1]})
		out, err = oneShareLink(row, err)
		return err
	})
	return out, err
}

// GetByTokenHash answers the link with the hash or [sharelink.ErrNotFound]. It runs across companies:
// the token is all the caller holds.
func (r *ShareLinkRepository) GetByTokenHash(ctx context.Context, hash [sha256.Size]byte) (*sharelink.ShareLink, error) {
	var out *sharelink.ShareLink
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		row, err := db.New(tx).GetShareLinkByTokenHash(ctx, hash[:])
		out, err = oneShareLink(row, err)
		return err
	})
	return out, err
}

func oneShareLink(row db.DocumentsShareLink, err error) (*sharelink.ShareLink, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, sharelink.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("share link repo: get: %w", err)
	}
	return rowToShareLink(row), nil
}

// ListBySource answers the document's links, newest first, at most limit.
func (r *ShareLinkRepository) ListBySource(ctx context.Context, tenantID tenant.ID, k kind.Slug, sourceID string, limit int) ([]*sharelink.ShareLink, error) {
	ids, err := shareLinkIDs(tenantID.String(), sourceID)
	if err != nil {
		return nil, fmt.Errorf("share link repo: %w", err)
	}
	var out []*sharelink.ShareLink
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		rows, err := q.ListShareLinksBySource(ctx, db.ListShareLinksBySourceParams{
			TenantID: ids[0], Kind: string(k), SourceID: ids[1],
			PageLimit: int32(min(max(limit, 0), sharelink.ListLimit+1)), //nolint:gosec // bounded by ListLimit
		})
		if err != nil {
			return fmt.Errorf("share link repo: list: %w", err)
		}
		out = make([]*sharelink.ShareLink, len(rows))
		for i, row := range rows {
			out[i] = rowToShareLink(row)
		}
		return nil
	})
	return out, err
}

// UpdateByID applies fn under a lock of the row and stores the revocation when fn answers true.
func (r *ShareLinkRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id sharelink.ID, fn func(*sharelink.ShareLink) (bool, error)) error {
	ids, err := shareLinkIDs(tenantID.String(), id.String())
	if err != nil {
		return fmt.Errorf("share link repo: %w", err)
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		row, err := q.GetShareLinkByIDForUpdate(ctx, db.GetShareLinkByIDForUpdateParams{TenantID: ids[0], ID: ids[1]})
		link, err := oneShareLink(row, err)
		if err != nil {
			return err
		}
		save, err := fn(link)
		if err != nil || !save {
			return err
		}
		member, operator, err := authorColumns(link.RevokedBy())
		if err != nil {
			return fmt.Errorf("share link repo: %w", err)
		}
		n, err := q.RevokeShareLink(ctx, db.RevokeShareLinkParams{
			TenantID: ids[0], ID: ids[1], RevokedAt: pgconv.PgRequiredTimestamp(link.RevokedAt()),
			RevokeReason: link.RevokeReason(), RevokedByMembershipID: member, RevokedByOperatorPersonID: operator,
		})
		if err != nil {
			return fmt.Errorf("share link repo: revoke: %w", err)
		}
		if n != 1 {
			return fmt.Errorf("share link repo: revoke changed %d rows", n)
		}
		return nil
	})
}

func rowToShareLink(row db.DocumentsShareLink) *sharelink.ShareLink {
	author := func(member, operator pgtype.UUID) sharelink.Author {
		var by sharelink.Author
		if member.Valid {
			by.MembershipID = membership.ID(pgconv.UUIDFromPg(member).String())
		}
		if operator.Valid {
			by.OperatorPersonID = pgconv.UUIDFromPg(operator).String()
		}
		return by
	}
	s := sharelink.Stored{
		ID:          sharelink.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID:    tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		RenditionID: rendition.ID(pgconv.UUIDFromPg(row.RenditionID).String()),
		Variant:     rendition.Variant(row.Variant),
		Kind:        kind.Slug(row.Kind), SourceID: pgconv.UUIDFromPg(row.SourceID).String(), TokenHash: row.TokenSha256,
		ExpiresAt: pgconv.TimeFromPg(row.ExpiresAt), CreatedAt: pgconv.TimeFromPg(row.CreatedAt),
		CreatedBy:    author(row.CreatedByMembershipID, row.CreatedByOperatorPersonID),
		RevokeReason: row.RevokeReason, RevokedBy: author(row.RevokedByMembershipID, row.RevokedByOperatorPersonID),
	}
	if row.RevokedAt.Valid {
		s.RevokedAt = pgconv.TimeFromPg(row.RevokedAt)
	}
	return sharelink.UnmarshalFromDB(s)
}
