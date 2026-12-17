package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/preference"
)

// PreferenceRepository is the pgx/sqlc-backed [preference.Repository]. The table is per person
// (no tenant column, no RLS), like identity.persons, so every statement runs at platform scope
// keyed on the person id the caller took from the verified token.
type PreferenceRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewPreferenceRepository wires the repository.
func NewPreferenceRepository(pool *pgxpool.Pool, tx *pg.Transactor) *PreferenceRepository {
	return &PreferenceRepository{pool: pool, tx: tx, q: db.New(pool)}
}

var _ preference.Repository = (*PreferenceRepository)(nil)

func (r *PreferenceRepository) runInTx(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, fn)
}

// Add satisfies [preference.Repository]; a second row for the person is [preference.ErrAlreadyExists].
func (r *PreferenceRepository) Add(ctx context.Context, p *preference.Preferences) error {
	pid, err := uuid.Parse(p.PersonID().String())
	if err != nil {
		return fmt.Errorf("preference repo: parse person id: %w", err)
	}
	v := p.Values()
	err = r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return r.q.WithTx(tx).InsertPersonPreferences(ctx, db.InsertPersonPreferencesParams{
			PersonID:     pgconv.PgUUID(pid),
			Palette:      string(v.Palette),
			Mode:         string(v.Mode),
			Dock:         string(v.Dock),
			AutoHideDock: v.AutoHideDock,
			Density:      string(v.Density),
			Transparency: string(v.Transparency),
			Shortcuts:    v.Shortcuts,
			UpdatedAt:    pgconv.PgRequiredTimestamp(p.UpdatedAt()),
		})
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pg.SQLStateUniqueViolation {
		return preference.ErrAlreadyExists
	}
	if err != nil {
		return fmt.Errorf("preference repo: insert: %w", err)
	}
	return nil
}

// GetByPersonID satisfies [preference.Repository].
func (r *PreferenceRepository) GetByPersonID(ctx context.Context, id preference.PersonID) (*preference.Preferences, error) {
	pid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("preference repo: parse person id: %w", err)
	}
	var out *preference.Preferences
	err = r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, gerr := r.q.WithTx(tx).GetPersonPreferences(ctx, pgconv.PgUUID(pid))
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return preference.ErrNotFound
			}
			return fmt.Errorf("preference repo: get: %w", gerr)
		}
		out = preferenceFromRow(row)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateByID satisfies [preference.Repository] (row-locked UpdateFn).
func (r *PreferenceRepository) UpdateByID(ctx context.Context, id preference.PersonID, mutator func(*preference.Preferences) (bool, error)) error {
	pid, err := uuid.Parse(id.String())
	if err != nil {
		return fmt.Errorf("preference repo: parse person id: %w", err)
	}
	return r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, gerr := q.GetPersonPreferencesForUpdate(ctx, pgconv.PgUUID(pid))
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return preference.ErrNotFound
			}
			return fmt.Errorf("preference repo: lock: %w", gerr)
		}
		p := preferenceFromRow(row)
		persist, merr := mutator(p)
		if merr != nil {
			return merr
		}
		if !persist {
			return nil
		}
		v := p.Values()
		if uerr := q.UpdatePersonPreferences(ctx, db.UpdatePersonPreferencesParams{
			PersonID:     pgconv.PgUUID(pid),
			Palette:      string(v.Palette),
			Mode:         string(v.Mode),
			Dock:         string(v.Dock),
			AutoHideDock: v.AutoHideDock,
			Density:      string(v.Density),
			Transparency: string(v.Transparency),
			Shortcuts:    v.Shortcuts,
			UpdatedAt:    pgconv.PgRequiredTimestamp(p.UpdatedAt()),
		}); uerr != nil {
			return fmt.Errorf("preference repo: update: %w", uerr)
		}
		return nil
	})
}

func preferenceFromRow(row db.IdentityPersonPreference) *preference.Preferences {
	return preference.UnmarshalFromDB(
		preference.PersonID(pgconv.UUIDFromPg(row.PersonID).String()),
		preference.Values{
			Palette:      preference.Palette(row.Palette),
			Mode:         preference.Mode(row.Mode),
			Dock:         preference.Dock(row.Dock),
			AutoHideDock: row.AutoHideDock,
			Density:      preference.Density(row.Density),
			Transparency: preference.Transparency(row.Transparency),
			Shortcuts:    row.Shortcuts,
		},
		pgconv.TimeFromPg(row.UpdatedAt),
	)
}
