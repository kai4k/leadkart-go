package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
)

// LeadSettingsRepository is the pgx/sqlc-backed [leadsettings.Repository].
type LeadSettingsRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewLeadSettingsRepository wires the repository.
func NewLeadSettingsRepository(pool *pgxpool.Pool, tx *pg.Transactor) *LeadSettingsRepository {
	return &LeadSettingsRepository{tx: tx, q: db.New(pool)}
}

var _ leadsettings.Repository = (*LeadSettingsRepository)(nil)

// settingsRow is the columns both writes share.
func settingsRow(s *leadsettings.Settings) (db.InsertLeadSettingsParams, error) {
	ids, err := pgconv.ParseUUIDs("id", []string{s.TenantID().String(), s.UpdatedByMembershipID()})
	if err != nil {
		return db.InsertLeadSettingsParams{}, fmt.Errorf("crm lead settings repo: %w", err)
	}
	v := s.Values()
	fields, err := json.Marshal(v.CustomFields)
	if err != nil {
		return db.InsertLeadSettingsParams{}, fmt.Errorf("crm lead settings repo: encode fields: %w", err)
	}
	var key *string
	if v.WebFormKey != "" {
		key = &v.WebFormKey
	}
	return db.InsertLeadSettingsParams{
		TenantID: ids[0], MatureAfterDays: int32(v.MatureAfterDays), //nolint:gosec // bounded by the aggregate
		WebFormKey: key, WebFormTitle: v.WebFormTitle, CustomFields: fields, Version: int64(s.Version()),
		UpdatedAt: pgconv.PgRequiredTimestamp(s.UpdatedAt()), UpdatedByMembershipID: ids[1],
	}, nil
}

func rowToSettings(tenantID tenancy.ID, row db.CrmLeadSetting) (*leadsettings.Settings, error) {
	v := leadsettings.Values{MatureAfterDays: int(row.MatureAfterDays), WebFormTitle: row.WebFormTitle}
	if row.WebFormKey != nil {
		v.WebFormKey = *row.WebFormKey
	}
	if err := json.Unmarshal(row.CustomFields, &v.CustomFields); err != nil {
		return nil, fmt.Errorf("crm lead settings repo: decode fields: %w", err)
	}
	return leadsettings.UnmarshalFromDB(tenantID, v, pgconv.TimeFromPg(row.UpdatedAt),
		pgconv.UUIDFromPg(row.UpdatedByMembershipID).String(), int(row.Version)), nil
}

// Add satisfies [leadsettings.Repository].
func (r *LeadSettingsRepository) Add(ctx context.Context, s *leadsettings.Settings) error {
	arg, err := settingsRow(s)
	if err != nil {
		return err
	}
	return runInTx(ctx, r.tx, s.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		n, err := r.q.WithTx(tx).InsertLeadSettings(ctx, arg)
		if err != nil {
			return fmt.Errorf("crm lead settings repo: insert: %w", err)
		}
		if n == 0 {
			return leadsettings.ErrExists
		}
		return nil
	})
}

// UpdateByID satisfies [leadsettings.Repository].
func (r *LeadSettingsRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, fn func(*leadsettings.Settings) error) error {
	return runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		s, err := readSettings(ctx, tenantID, func(ctx context.Context, tid pgtype.UUID) (db.CrmLeadSetting, error) {
			return q.LockLeadSettings(ctx, tid)
		})
		if err != nil {
			return err
		}
		if err := fn(s); err != nil {
			return err
		}
		arg, err := settingsRow(s)
		if err != nil {
			return err
		}
		if err := q.UpdateLeadSettings(ctx, db.UpdateLeadSettingsParams{
			TenantID: arg.TenantID, MatureAfterDays: arg.MatureAfterDays, WebFormKey: arg.WebFormKey, WebFormTitle: arg.WebFormTitle,
			CustomFields: arg.CustomFields, Version: arg.Version, UpdatedAt: arg.UpdatedAt, UpdatedByMembershipID: arg.UpdatedByMembershipID,
		}); err != nil {
			return fmt.Errorf("crm lead settings repo: update: %w", err)
		}
		return nil
	})
}

// GetByTenant satisfies [leadsettings.Repository].
func (r *LeadSettingsRepository) GetByTenant(ctx context.Context, tenantID tenancy.ID) (*leadsettings.Settings, error) {
	var out *leadsettings.Settings
	err := runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		out, err = readSettings(ctx, tenantID, func(ctx context.Context, tid pgtype.UUID) (db.CrmLeadSetting, error) {
			return r.q.WithTx(tx).GetLeadSettings(ctx, tid)
		})
		return err
	})
	return out, err
}

// readSettings is the company's row as read finds it.
func readSettings(ctx context.Context, tenantID tenancy.ID, read func(context.Context, pgtype.UUID) (db.CrmLeadSetting, error)) (*leadsettings.Settings, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("crm lead settings repo: %w", err)
	}
	row, err := read(ctx, tid)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, leadsettings.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("crm lead settings repo: read: %w", err)
	}
	return rowToSettings(tenantID, row)
}

// GetTenantByWebFormKey satisfies [leadsettings.Repository].
func (r *LeadSettingsRepository) GetTenantByWebFormKey(ctx context.Context, key string) (tenancy.ID, error) {
	var out tenancy.ID
	err := r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tid, err := r.q.WithTx(tx).GetTenantByWebFormKeyAllTenants(ctx, key)
		if errors.Is(err, pgx.ErrNoRows) {
			return leadsettings.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("crm lead settings repo: by web form key: %w", err)
		}
		out = tenancy.ID(pgconv.UUIDFromPg(tid).String())
		return nil
	})
	return out, err
}
