package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/companysettings/adapters/db"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/documentsettings"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// DocumentSettingsRepository is the pgx/sqlc-backed [documentsettings.Repository]. Tenant-scoped:
// every read and write binds app.tenant_id through the transactor (TxScopeTenant), so RLS gates the
// table.
type DocumentSettingsRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewDocumentSettingsRepository wires the repository.
func NewDocumentSettingsRepository(pool *pgxpool.Pool, tx *pg.Transactor) *DocumentSettingsRepository {
	return &DocumentSettingsRepository{tx: tx, q: db.New(pool)}
}

var _ documentsettings.Repository = (*DocumentSettingsRepository)(nil)

// runInTx joins the surrounding UoW tx when ctx carries one, else opens a tenant-scoped tx.
func (r *DocumentSettingsRepository) runInTx(ctx context.Context, tenantID tenant.ID, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID.String(), fn)
}

// GetByID satisfies [documentsettings.Repository].
func (r *DocumentSettingsRepository) GetByID(ctx context.Context, tenantID tenant.ID) (*documentsettings.Settings, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("document settings repo: parse tenant id: %w", err)
	}
	var out *documentsettings.Settings
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		row, err := loadDocumentSettings(ctx, r.q.WithTx(tx), pgconv.PgUUID(tid))
		if errors.Is(err, documentsettings.ErrNotFound) {
			out, err = documentsettings.New(tenantID)
			return err
		}
		if err != nil {
			return fmt.Errorf("document settings repo: get: %w", err)
		}
		out, err = hydrateDocumentSettings(tenantID, row)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateByID satisfies [documentsettings.Repository].
func (r *DocumentSettingsRepository) UpdateByID(
	ctx context.Context,
	tenantID tenant.ID,
	mutator func(*documentsettings.Settings) (bool, error),
) error {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return fmt.Errorf("document settings repo: parse tenant id: %w", err)
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		pt := pgconv.PgUUID(tid)
		if err := q.InsertDocumentSettingsIfAbsent(ctx, pt); err != nil {
			return fmt.Errorf("document settings repo: create version-0 row: %w", err)
		}
		row, err := q.GetDocumentSettingsForUpdate(ctx, pt)
		if err != nil {
			return fmt.Errorf("document settings repo: lock: %w", err)
		}
		s, err := hydrateDocumentSettings(tenantID, row)
		if err != nil {
			return err
		}
		persist, err := mutator(s)
		if err != nil {
			return err
		}
		if !persist {
			return nil
		}
		params, err := documentSettingsParams(pt, s)
		if err != nil {
			return err
		}
		if err := q.UpdateDocumentSettings(ctx, params); err != nil {
			return fmt.Errorf("document settings repo: update: %w", err)
		}
		return nil
	})
}

// loadDocumentSettings is the company's stored row, or [documentsettings.ErrNotFound].
func loadDocumentSettings(ctx context.Context, q *db.Queries, pt pgtype.UUID) (db.CompanysettingsDocumentSetting, error) {
	row, err := q.GetDocumentSettings(ctx, pt)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, documentsettings.ErrNotFound
	}
	return row, err
}

func hydrateDocumentSettings(tenantID tenant.ID, row db.CompanysettingsDocumentSetting) (*documentsettings.Settings, error) {
	// The version-0 row only exists to be locked: it reads as never saved.
	if row.Version == 0 {
		return documentsettings.New(tenantID)
	}
	var labels map[string][]string
	if err := json.Unmarshal(row.CopyLabels, &labels); err != nil {
		return nil, fmt.Errorf("document settings repo: stored copy labels: %w", err)
	}
	by := documentsettings.Author{OperatorID: uuidText(row.UpdatedByOperatorPersonID)}
	by.MembershipID = membership.ID(uuidText(row.UpdatedByMembershipID))
	return documentsettings.UnmarshalFromDB(documentsettings.Snapshot{
		TenantID: tenantID,
		Fields: documentsettings.Fields{
			LogoFileID: uuidText(row.LogoFileID), SignatureFileID: uuidText(row.SignatureFileID),
			Phone: row.Phone, Email: row.Email, Website: row.Website,
			SignatoryName: row.SignatoryName, SignatoryTitle: row.SignatoryTitle,
			PrintBankAccountID: uuidText(row.PrintBankAccountID), UPIID: row.UpiID, ShowUPIQR: row.ShowUpiQr,
			InvoiceTerms: row.InvoiceTerms, Declaration: row.Declaration, Jurisdiction: row.Jurisdiction,
			CopyLabels: labels,
		},
		Version: row.Version, UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt), UpdatedBy: by,
	}), nil
}

// uuidText is the text of a nullable uuid column; empty for NULL.
func uuidText(v pgtype.UUID) string {
	if !v.Valid {
		return ""
	}
	return pgconv.UUIDFromPg(v).String()
}

// optionalUUID is the column value of an id that may be empty.
func optionalUUID(id string) (pgtype.UUID, error) {
	if id == "" {
		return pgtype.UUID{}, nil
	}
	u, err := uuid.Parse(id)
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("document settings repo: parse id: %w", err)
	}
	return pgconv.PgUUID(u), nil
}

func documentSettingsParams(tid pgtype.UUID, s *documentsettings.Settings) (db.UpdateDocumentSettingsParams, error) {
	f := s.Fields()
	labels, err := json.Marshal(f.CopyLabels)
	if err != nil {
		return db.UpdateDocumentSettingsParams{}, fmt.Errorf("document settings repo: encode copy labels: %w", err)
	}
	p := db.UpdateDocumentSettingsParams{
		TenantID: tid, Phone: f.Phone, Email: f.Email, Website: f.Website,
		SignatoryName: f.SignatoryName, SignatoryTitle: f.SignatoryTitle, UpiID: f.UPIID, ShowUpiQr: f.ShowUPIQR,
		InvoiceTerms: f.InvoiceTerms, Declaration: f.Declaration, Jurisdiction: f.Jurisdiction,
		CopyLabels: labels, Version: s.Version(), UpdatedAt: pgconv.PgRequiredTimestamp(s.UpdatedAt()),
	}
	for _, ref := range []struct {
		id  string
		dst *pgtype.UUID
	}{
		{f.LogoFileID, &p.LogoFileID},
		{f.SignatureFileID, &p.SignatureFileID},
		{f.PrintBankAccountID, &p.PrintBankAccountID},
		{s.UpdatedBy().MembershipID.String(), &p.UpdatedByMembershipID},
		{s.UpdatedBy().OperatorID, &p.UpdatedByOperatorPersonID},
	} {
		if *ref.dst, err = optionalUUID(ref.id); err != nil {
			return db.UpdateDocumentSettingsParams{}, err
		}
	}
	return p, nil
}
