// company_licence_repository_pg.go — a company's drug licences (migration 20261230010003).

package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

const constraintDrugLicenceNumber = "uq_identity_company_drug_licences_number"

// CompanyLicenceRepository is the pgx/sqlc-backed [companylicence.Repository].
type CompanyLicenceRepository struct {
	tx *pg.Transactor
}

// NewCompanyLicenceRepository wires the repository.
func NewCompanyLicenceRepository(tx *pg.Transactor) *CompanyLicenceRepository {
	if tx == nil {
		panic("adapters: NewCompanyLicenceRepository transactor required")
	}
	return &CompanyLicenceRepository{tx: tx}
}

var _ companylicence.Repository = (*CompanyLicenceRepository)(nil)

// runInTx joins the transaction on ctx, else runs fn in a fresh tenant-scoped one (TxScopeTenant).
func (r *CompanyLicenceRepository) runInTx(ctx context.Context, tenantID tenant.ID, fn func(ctx context.Context, q *db.Queries) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, db.New(tx))
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, db.New(tx))
	})
}

// Add stores a new licence under the company's licence lock, so the limit holds.
func (r *CompanyLicenceRepository) Add(ctx context.Context, l *companylicence.Licence) error {
	ids, err := parseLicenceIDs(l.TenantID().String(), l.ID().String())
	if err != nil {
		return err
	}
	by := l.CreatedBy()
	member, err := optionalLicenceUUID(by.MembershipID.String())
	if err != nil {
		return err
	}
	operator, err := optionalLicenceUUID(by.OperatorPersonID)
	if err != nil {
		return err
	}
	return r.runInTx(ctx, l.TenantID(), func(ctx context.Context, q *db.Queries) error {
		if err := q.LockCompanyDrugLicences(ctx, ids[0]); err != nil {
			return fmt.Errorf("drug licence repo: lock: %w", err)
		}
		n, err := q.CountCompanyDrugLicences(ctx, ids[0])
		if err != nil {
			return fmt.Errorf("drug licence repo: count: %w", err)
		}
		if n >= companylicence.MaxPerCompany {
			return companylicence.ErrLimit
		}
		validity := l.Validity()
		err = q.InsertCompanyDrugLicence(ctx, db.InsertCompanyDrugLicenceParams{
			TenantID: ids[0], ID: ids[1], Forms: licenceForms(l), Number: l.Number().String(),
			IssuingStateCode: l.IssuingStateCode(), ValidFrom: pgconv.PgDate(validity.ValidFrom), ValidTo: licenceEnd(validity.ValidTo),
			Active: l.Active(), Version: l.Version(), CreatedAt: pgconv.PgRequiredTimestamp(l.CreatedAt()),
			UpdatedAt: pgconv.PgRequiredTimestamp(l.UpdatedAt()), CreatedByMembershipID: member, CreatedByOperatorPersonID: operator,
		})
		return licenceWriteError("insert", err)
	})
}

// UpdateByID applies updateFn under a lock of the row and stores the licence when it reports true.
func (r *CompanyLicenceRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id companylicence.ID, updateFn func(*companylicence.Licence) (bool, error)) error {
	ids, err := parseLicenceIDs(tenantID.String(), id.String())
	if err != nil {
		return err
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		row, err := q.GetCompanyDrugLicenceForUpdate(ctx, db.GetCompanyDrugLicenceForUpdateParams{TenantID: ids[0], ID: ids[1]})
		l, err := oneLicence(row, err)
		if err != nil {
			return err
		}
		save, err := updateFn(l)
		if err != nil || !save {
			return err
		}
		validity := l.Validity()
		n, err := q.UpdateCompanyDrugLicence(ctx, db.UpdateCompanyDrugLicenceParams{
			TenantID: ids[0], ID: ids[1], Forms: licenceForms(l), Number: l.Number().String(),
			IssuingStateCode: l.IssuingStateCode(), ValidFrom: pgconv.PgDate(validity.ValidFrom), ValidTo: licenceEnd(validity.ValidTo),
			Active: l.Active(), Version: l.Version(), UpdatedAt: pgconv.PgRequiredTimestamp(l.UpdatedAt()),
		})
		if err != nil {
			return licenceWriteError("update", err)
		}
		if n != 1 {
			return fmt.Errorf("drug licence repo: update changed %d rows", n)
		}
		return nil
	})
}

// GetByID answers the company's licence or [companylicence.ErrNotFound].
func (r *CompanyLicenceRepository) GetByID(ctx context.Context, tenantID tenant.ID, id companylicence.ID) (*companylicence.Licence, error) {
	ids, err := parseLicenceIDs(tenantID.String(), id.String())
	if err != nil {
		return nil, err
	}
	var out *companylicence.Licence
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		row, err := q.GetCompanyDrugLicence(ctx, db.GetCompanyDrugLicenceParams{TenantID: ids[0], ID: ids[1]})
		out, err = oneLicence(row, err)
		return err
	})
	return out, err
}

// ListByTenant answers the company's licences, oldest first.
func (r *CompanyLicenceRepository) ListByTenant(ctx context.Context, tenantID tenant.ID) ([]*companylicence.Licence, error) {
	ids, err := parseLicenceIDs(tenantID.String())
	if err != nil {
		return nil, err
	}
	var out []*companylicence.Licence
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		rows, err := q.ListCompanyDrugLicences(ctx, db.ListCompanyDrugLicencesParams{TenantID: ids[0], PageLimit: companylicence.MaxPerCompany})
		if err != nil {
			return fmt.Errorf("drug licence repo: list: %w", err)
		}
		out = make([]*companylicence.Licence, len(rows))
		for i, row := range rows {
			if out[i], err = oneLicence(row, nil); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

func parseLicenceIDs(raw ...string) ([]pgtype.UUID, error) {
	out := make([]pgtype.UUID, len(raw))
	for i, s := range raw {
		id, err := pgconv.ParseUUID("drug licence id", s)
		if err != nil {
			return nil, fmt.Errorf("drug licence repo: %w", err)
		}
		out[i] = id
	}
	return out, nil
}

// optionalLicenceUUID is NULL for an absent author column.
func optionalLicenceUUID(raw string) (pgtype.UUID, error) {
	if raw == "" {
		return pgtype.UUID{}, nil
	}
	ids, err := parseLicenceIDs(raw)
	if err != nil {
		return pgtype.UUID{}, err
	}
	return ids[0], nil
}

func licenceForms(l *companylicence.Licence) []string {
	forms := l.Forms()
	out := make([]string, len(forms))
	for i, f := range forms {
		out[i] = string(f)
	}
	return out
}

func licenceEnd(t *time.Time) pgtype.Date {
	if t == nil {
		return pgtype.Date{}
	}
	return pgconv.PgDate(*t)
}

func licenceWriteError(op string, err error) error {
	switch {
	case err == nil:
		return nil
	case isUniqueViolationOf(err, constraintDrugLicenceNumber):
		return companylicence.ErrDuplicate
	default:
		return fmt.Errorf("drug licence repo: %s: %w", op, err)
	}
}

func oneLicence(row db.IdentityCompanyDrugLicence, err error) (*companylicence.Licence, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, companylicence.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("drug licence repo: get: %w", err)
	}
	s := companylicence.Snapshot{
		ID:       companylicence.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID: tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		Forms:    row.Forms, Number: row.Number, IssuingStateCode: row.IssuingStateCode,
		ValidFrom: pgconv.TimeFromPgDate(row.ValidFrom), Active: row.Active, Version: row.Version,
		CreatedAt: pgconv.TimeFromPg(row.CreatedAt), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
	}
	if row.ValidTo.Valid {
		end := pgconv.TimeFromPgDate(row.ValidTo)
		s.ValidTo = &end
	}
	if row.CreatedByMembershipID.Valid {
		s.CreatedBy.MembershipID = membership.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String())
	}
	if row.CreatedByOperatorPersonID.Valid {
		s.CreatedBy.OperatorPersonID = pgconv.UUIDFromPg(row.CreatedByOperatorPersonID).String()
	}
	return companylicence.UnmarshalFromDB(s), nil
}

// LicensedCompanies answers which of the companies hold an active licence in force on day. It reads
// across companies, for the operator's list.
func (r *CompanyLicenceRepository) LicensedCompanies(ctx context.Context, tenantIDs []tenant.ID, day time.Time) (map[tenant.ID]bool, error) {
	raw := make([]string, len(tenantIDs))
	for i, t := range tenantIDs {
		raw[i] = t.String()
	}
	ids, err := parseLicenceIDs(raw...)
	if err != nil {
		return nil, err
	}
	out := make(map[tenant.ID]bool, len(tenantIDs))
	err = r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := db.New(tx).ListCompaniesLicensedOn(ctx, db.ListCompaniesLicensedOnParams{TenantIds: ids, Day: pgconv.PgDate(day)})
		if err != nil {
			return fmt.Errorf("drug licence repo: licensed companies: %w", err)
		}
		for _, id := range rows {
			out[tenant.ID(pgconv.UUIDFromPg(id).String())] = true
		}
		return nil
	})
	return out, err
}
