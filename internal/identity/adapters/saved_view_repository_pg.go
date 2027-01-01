package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
)

// SavedViewRepository is the pgx/sqlc [savedview.Repository] and, through [SavedViewRepository.Defaults],
// its default rows. It joins an ambient UnitOfWork transaction.
type SavedViewRepository struct{ tx *pg.Transactor }

// NewSavedViewRepository wires the repository.
func NewSavedViewRepository(tx *pg.Transactor) *SavedViewRepository {
	return &SavedViewRepository{tx: tx}
}

var (
	_ savedview.Repository      = (*SavedViewRepository)(nil)
	_ savedview.OwnerListLocker = (*SavedViewRepository)(nil)
)

func (r *SavedViewRepository) runInTx(ctx context.Context, fn func(ctx context.Context, q *db.Queries) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, db.New(tx))
	}
	return r.tx.WithinTxPgx(ctx, pg.TxScopeTenant, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, db.New(tx))
	})
}

func pgID(what, id string) (pgtype.UUID, error) {
	u, err := uuid.Parse(id)
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("saved view repo: parse %s id: %w", what, err)
	}
	return pgconv.PgUUID(u), nil
}

func ownerIDs(tenantID tenancy.ID, owner memberid.ID) (tid, oid pgtype.UUID, err error) {
	if tid, err = pgID("tenant", tenantID.String()); err != nil {
		return tid, oid, err
	}
	oid, err = pgID("member", owner.String())
	return tid, oid, err
}

// LockOwnerList satisfies [savedview.Repository]; it needs an ambient transaction, without which
// the lock would be released at once.
func (r *SavedViewRepository) LockOwnerList(ctx context.Context, tenantID tenancy.ID, owner memberid.ID, listKey string) error {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return errors.New("saved view repo: the lock requires an ambient UnitOfWork transaction")
	}
	tid, oid, err := ownerIDs(tenantID, owner)
	if err != nil {
		return err
	}
	if err := db.New(tx).LockSavedViewOwnerList(ctx, db.LockSavedViewOwnerListParams{TenantID: tid, OwnerID: oid, ListKey: listKey}); err != nil {
		return fmt.Errorf("saved view repo: lock: %w", err)
	}
	return nil
}

// CountLive satisfies [savedview.Repository].
func (r *SavedViewRepository) CountLive(ctx context.Context, tenantID tenancy.ID, owner memberid.ID, listKey string) (int, error) {
	tid, oid, err := ownerIDs(tenantID, owner)
	if err != nil {
		return 0, err
	}
	var n int64
	err = r.runInTx(ctx, func(ctx context.Context, q *db.Queries) error {
		n, err = q.CountLiveSavedViews(ctx, db.CountLiveSavedViewsParams{TenantID: tid, OwnerID: oid, ListKey: listKey})
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("saved view repo: count: %w", err)
	}
	return int(n), nil
}

// Add satisfies [savedview.Repository].
func (r *SavedViewRepository) Add(ctx context.Context, v *savedview.View) error {
	tid, oid, err := ownerIDs(v.TenantID(), v.Owner())
	if err != nil {
		return err
	}
	id, err := pgID("view", v.ID().String())
	if err != nil {
		return err
	}
	err = r.runInTx(ctx, func(ctx context.Context, q *db.Queries) error {
		return q.InsertSavedView(ctx, db.InsertSavedViewParams{
			ID: id, TenantID: tid, CreatedByMembershipID: oid, ListKey: v.ListKey(), Name: v.Name(),
			Visibility: string(v.Visibility()), Payload: v.Payload(),
			ArchivedAt: pgconv.PgTimestamp(v.ArchivedAt()),
			CreatedAt:  pgconv.PgRequiredTimestamp(v.CreatedAt()),
			UpdatedAt:  pgconv.PgRequiredTimestamp(v.UpdatedAt()),
			Alerts:     v.Alerts(),
		})
	})
	if isUniqueViolation(err) {
		return savedview.ErrNameTaken
	}
	if err != nil {
		return fmt.Errorf("saved view repo: insert: %w", err)
	}
	return nil
}

// GetByID satisfies [savedview.Repository].
func (r *SavedViewRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id savedview.ID) (*savedview.View, error) {
	tid, err := pgID("tenant", tenantID.String())
	if err != nil {
		return nil, err
	}
	vid, err := pgID("view", id.String())
	if err != nil {
		return nil, savedview.ErrNotFound
	}
	var out *savedview.View
	err = r.runInTx(ctx, func(ctx context.Context, q *db.Queries) error {
		row, gerr := q.GetSavedView(ctx, db.GetSavedViewParams{TenantID: tid, ID: vid})
		if errors.Is(gerr, pgx.ErrNoRows) {
			return savedview.ErrNotFound
		}
		if gerr != nil {
			return fmt.Errorf("saved view repo: get: %w", gerr)
		}
		out = savedViewFromRow(row)
		return nil
	})
	return out, err
}

// ListVisible satisfies [savedview.Repository].
func (r *SavedViewRepository) ListVisible(ctx context.Context, tenantID tenancy.ID, owner memberid.ID, managers []memberid.ID, listKey string) ([]*savedview.View, error) {
	tid, oid, err := ownerIDs(tenantID, owner)
	if err != nil {
		return nil, err
	}
	owners := []pgtype.UUID{oid}
	for _, m := range managers {
		id, perr := pgID("manager", m.String())
		if perr != nil {
			return nil, perr
		}
		owners = append(owners, id)
	}
	var out []*savedview.View
	err = r.runInTx(ctx, func(ctx context.Context, q *db.Queries) error {
		rows, lerr := q.ListVisibleSavedViews(ctx, db.ListVisibleSavedViewsParams{TenantID: tid, OwnerIds: owners, ListKey: listKey, OwnerID: oid})
		if lerr != nil {
			return lerr
		}
		for _, row := range rows {
			out = append(out, savedViewFromRow(row))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("saved view repo: list: %w", err)
	}
	return out, nil
}

// ListAlerting answers every company's live views of one list that ask for alerts. It reads
// across companies, so it opens the platform scope.
func (r *SavedViewRepository) ListAlerting(ctx context.Context, listKey string) ([]*savedview.View, error) {
	var out []*savedview.View
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := db.New(tx).ListAlertingSavedViews(ctx, listKey)
		for _, row := range rows {
			out = append(out, savedViewFromRow(db.IdentitySavedView(row)))
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("saved view repo: list alerting: %w", err)
	}
	return out, nil
}

// UpdateByID satisfies [savedview.Repository] (row-locked UpdateFn).
func (r *SavedViewRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id savedview.ID, mutator func(*savedview.View) (bool, error)) error {
	tid, err := pgID("tenant", tenantID.String())
	if err != nil {
		return err
	}
	vid, err := pgID("view", id.String())
	if err != nil {
		return savedview.ErrNotFound
	}
	return r.runInTx(ctx, func(ctx context.Context, q *db.Queries) error {
		row, gerr := q.GetSavedViewForUpdate(ctx, db.GetSavedViewForUpdateParams{TenantID: tid, ID: vid})
		if errors.Is(gerr, pgx.ErrNoRows) {
			return savedview.ErrNotFound
		}
		if gerr != nil {
			return fmt.Errorf("saved view repo: lock row: %w", gerr)
		}
		v := savedViewFromRow(row)
		persist, merr := mutator(v)
		if merr != nil || !persist {
			return merr
		}
		if uerr := q.UpdateSavedView(ctx, db.UpdateSavedViewParams{
			TenantID: tid, ID: vid, Name: v.Name(), Visibility: string(v.Visibility()), Payload: v.Payload(),
			ArchivedAt: pgconv.PgTimestamp(v.ArchivedAt()), UpdatedAt: pgconv.PgRequiredTimestamp(v.UpdatedAt()),
			Alerts: v.Alerts(),
		}); uerr != nil {
			if isUniqueViolation(uerr) {
				return savedview.ErrNameTaken
			}
			return fmt.Errorf("saved view repo: update: %w", uerr)
		}
		return nil
	})
}

// Defaults is the [savedview.DefaultRepository] over the same transactor.
func (r *SavedViewRepository) Defaults() *SavedViewDefaultRepository {
	return &SavedViewDefaultRepository{views: r}
}

// SavedViewDefaultRepository persists each member's default view of each list.
type SavedViewDefaultRepository struct{ views *SavedViewRepository }

var _ savedview.DefaultRepository = (*SavedViewDefaultRepository)(nil)

func optionalViewID(id savedview.ID) (pgtype.UUID, error) {
	if id.IsZero() {
		return pgtype.UUID{}, nil
	}
	return pgID("view", id.String())
}

// Add satisfies [savedview.DefaultRepository].
func (r *SavedViewDefaultRepository) Add(ctx context.Context, d *savedview.Default) error {
	tid, oid, err := ownerIDs(d.TenantID(), d.Owner())
	if err != nil {
		return err
	}
	vid, err := optionalViewID(d.ViewID())
	if err != nil {
		return err
	}
	err = r.views.runInTx(ctx, func(ctx context.Context, q *db.Queries) error {
		return q.InsertSavedViewDefault(ctx, db.InsertSavedViewDefaultParams{
			TenantID: tid, CreatedByMembershipID: oid, ListKey: d.ListKey(), ViewID: vid,
			UpdatedAt: pgconv.PgRequiredTimestamp(d.UpdatedAt()),
		})
	})
	if isUniqueViolation(err) {
		return savedview.ErrAlreadyExists
	}
	if err != nil {
		return fmt.Errorf("saved view repo: insert default: %w", err)
	}
	return nil
}

// GetByList satisfies [savedview.DefaultRepository].
func (r *SavedViewDefaultRepository) GetByList(ctx context.Context, tenantID tenancy.ID, owner memberid.ID, listKey string) (*savedview.Default, error) {
	tid, oid, err := ownerIDs(tenantID, owner)
	if err != nil {
		return nil, err
	}
	var out *savedview.Default
	err = r.views.runInTx(ctx, func(ctx context.Context, q *db.Queries) error {
		row, gerr := q.GetSavedViewDefault(ctx, db.GetSavedViewDefaultParams{TenantID: tid, CreatedByMembershipID: oid, ListKey: listKey})
		if errors.Is(gerr, pgx.ErrNoRows) {
			return savedview.ErrNotFound
		}
		if gerr != nil {
			return fmt.Errorf("saved view repo: get default: %w", gerr)
		}
		out = savedViewDefaultFromRow(row)
		return nil
	})
	return out, err
}

// UpdateByKeys satisfies [savedview.DefaultRepository] (row-locked UpdateFn).
func (r *SavedViewDefaultRepository) UpdateByKeys(ctx context.Context, tenantID tenancy.ID, owner memberid.ID, listKey string, mutator func(*savedview.Default) (bool, error)) error {
	tid, oid, err := ownerIDs(tenantID, owner)
	if err != nil {
		return err
	}
	return r.views.runInTx(ctx, func(ctx context.Context, q *db.Queries) error {
		row, gerr := q.GetSavedViewDefaultForUpdate(ctx, db.GetSavedViewDefaultForUpdateParams{TenantID: tid, CreatedByMembershipID: oid, ListKey: listKey})
		if errors.Is(gerr, pgx.ErrNoRows) {
			return savedview.ErrNotFound
		}
		if gerr != nil {
			return fmt.Errorf("saved view repo: lock default: %w", gerr)
		}
		d := savedViewDefaultFromRow(row)
		persist, merr := mutator(d)
		if merr != nil || !persist {
			return merr
		}
		vid, verr := optionalViewID(d.ViewID())
		if verr != nil {
			return verr
		}
		if uerr := q.UpdateSavedViewDefault(ctx, db.UpdateSavedViewDefaultParams{
			TenantID: tid, CreatedByMembershipID: oid, ListKey: listKey, ViewID: vid,
			UpdatedAt: pgconv.PgRequiredTimestamp(d.UpdatedAt()),
		}); uerr != nil {
			return fmt.Errorf("saved view repo: update default: %w", uerr)
		}
		return nil
	})
}

func savedViewFromRow(row db.IdentitySavedView) *savedview.View {
	return savedview.UnmarshalFromDB(savedview.Snapshot{
		ID:         savedview.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID:   tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		Owner:      memberid.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
		ListKey:    row.ListKey,
		Name:       row.Name,
		Visibility: savedview.Visibility(row.Visibility),
		Payload:    row.Payload,
		Alerts:     row.Alerts,
		ArchivedAt: pgconv.TimeFromPg(row.ArchivedAt),
		CreatedAt:  pgconv.TimeFromPg(row.CreatedAt),
		UpdatedAt:  pgconv.TimeFromPg(row.UpdatedAt),
	})
}

func savedViewDefaultFromRow(row db.IdentitySavedViewDefault) *savedview.Default {
	var view savedview.ID
	if row.ViewID.Valid {
		view = savedview.ID(pgconv.UUIDFromPg(row.ViewID).String())
	}
	return savedview.UnmarshalDefaultFromDB(
		tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		memberid.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
		row.ListKey, view, pgconv.TimeFromPg(row.UpdatedAt),
	)
}
