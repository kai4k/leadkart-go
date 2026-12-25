// Package adapters is the home module's storage.
package adapters

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/adapters/db"
	"github.com/leadkart/leadkart-go/internal/home/domain/memberlayout"
)

// LayoutRepository stores members' widget layouts.
type LayoutRepository struct{ tx *pg.Transactor }

// NewLayoutRepository wires the repository.
func NewLayoutRepository(tx *pg.Transactor) *LayoutRepository {
	if tx == nil {
		panic("adapters: NewLayoutRepository needs a transactor")
	}
	return &LayoutRepository{tx: tx}
}

var _ memberlayout.Repository = (*LayoutRepository)(nil)

func (r *LayoutRepository) runInTx(ctx context.Context, fn func(ctx context.Context, q *db.Queries) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, db.New(tx))
	}
	return r.tx.WithinTxPgx(ctx, pg.TxScopeTenant, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, db.New(tx))
	})
}

// GetByKeys answers the stored layout, or a new one when there is none.
func (r *LayoutRepository) GetByKeys(ctx context.Context, tenantID tenancy.ID, member, kind string) (*memberlayout.MemberLayout, error) {
	tid, mid, err := layoutKey(tenantID, member)
	if err != nil {
		return nil, err
	}
	out, err := memberlayout.NewMemberLayout(tenantID, member, kind)
	if err != nil {
		return nil, err
	}
	err = r.runInTx(ctx, func(ctx context.Context, q *db.Queries) error {
		rows, err := q.GetMemberLayout(ctx, db.GetMemberLayoutParams{TenantID: tid, MembershipID: mid, Kind: kind})
		if err != nil {
			return fmt.Errorf("home layout: get: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}
		out, err = layoutFromRow(tenantID, member, kind, db.LockMemberLayoutRow(rows[0]))
		return err
	})
	return out, err
}

// UpdateByID locks the row (if any), runs mutate and saves.
func (r *LayoutRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, member, kind string, mutate func(*memberlayout.MemberLayout) error) error {
	tid, mid, err := layoutKey(tenantID, member)
	if err != nil {
		return err
	}
	return r.runInTx(ctx, func(ctx context.Context, q *db.Queries) error {
		m, err := memberlayout.NewMemberLayout(tenantID, member, kind)
		if err != nil {
			return err
		}
		rows, err := q.LockMemberLayout(ctx, db.LockMemberLayoutParams{TenantID: tid, MembershipID: mid, Kind: kind})
		if err != nil {
			return fmt.Errorf("home layout: lock: %w", err)
		}
		if len(rows) > 0 {
			if m, err = layoutFromRow(tenantID, member, kind, rows[0]); err != nil {
				return err
			}
		}
		stored := m.Version() > 0
		if err := mutate(m); err != nil {
			return err
		}
		raw, err := json.Marshal(m.Layout())
		if err != nil {
			return fmt.Errorf("home layout: encode: %w", err)
		}
		at := pgconv.PgTimestamp(m.UpdatedAt())
		if stored {
			return q.UpdateMemberLayout(ctx, db.UpdateMemberLayoutParams{TenantID: tid, MembershipID: mid, Kind: kind, Layout: raw, Version: m.Version(), UpdatedAt: at})
		}
		n, err := q.InsertMemberLayout(ctx, db.InsertMemberLayoutParams{TenantID: tid, MembershipID: mid, Kind: kind, Layout: raw, Version: m.Version(), UpdatedAt: at})
		if err != nil {
			return fmt.Errorf("home layout: insert: %w", err)
		}
		if n == 0 {
			return memberlayout.ErrVersionConflict
		}
		return nil
	})
}

func layoutKey(tenantID tenancy.ID, member string) (tid, mid pgtype.UUID, err error) {
	t, err := uuid.Parse(tenantID.String())
	if err != nil {
		return tid, mid, fmt.Errorf("home layout: parse tenant id: %w", err)
	}
	m, err := uuid.Parse(member)
	if err != nil {
		return tid, mid, fmt.Errorf("home layout: parse member id: %w", err)
	}
	return pgconv.PgUUID(t), pgconv.PgUUID(m), nil
}

func layoutFromRow(tenantID tenancy.ID, member, kind string, row db.LockMemberLayoutRow) (*memberlayout.MemberLayout, error) {
	var l memberlayout.Layout
	if err := json.Unmarshal(row.Layout, &l); err != nil {
		return nil, fmt.Errorf("home layout: decode: %w", err)
	}
	return memberlayout.UnmarshalMemberLayoutFromDB(tenantID, member, kind, l, row.Version, row.UpdatedAt.Time), nil
}
