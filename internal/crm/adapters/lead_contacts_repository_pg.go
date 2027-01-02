package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/domain/contactperson"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadlicence"
)

// LeadContactRepository is the pgx/sqlc-backed [contactperson.Repository].
type LeadContactRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewLeadContactRepository wires the repository.
func NewLeadContactRepository(pool *pgxpool.Pool, tx *pg.Transactor) *LeadContactRepository {
	return &LeadContactRepository{tx: tx, q: db.New(pool)}
}

// runInTx joins a surrounding unit of work when ctx carries one, else opens the company's own.
// The tenant is bound as TxScopeTenant would bind it.
func runInTx(ctx context.Context, t *pg.Transactor, tenantID tenancy.ID, fn func(context.Context, pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return t.WithinTxPgxTenant(ctx, tenantID, fn)
}

func uuids(ss ...string) ([]pgtype.UUID, error) {
	out := make([]pgtype.UUID, len(ss))
	for i, s := range ss {
		u, err := pgconv.ParseUUID("id", s)
		if err != nil {
			return nil, fmt.Errorf("crm: %w", err)
		}
		out[i] = u
	}
	return out, nil
}

// Add satisfies [contactperson.Repository].
func (r *LeadContactRepository) Add(ctx context.Context, c *contactperson.Contact) error {
	s := c.Snapshot()
	ids, err := uuids(s.ID.String(), s.TenantID.String(), s.LeadID.String())
	if err != nil {
		return err
	}
	return runInTx(ctx, r.tx, s.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if err := q.LockCrmLeadForContacts(ctx, db.LockCrmLeadForContactsParams{TenantID: ids[1], ID: ids[2]}); err != nil {
			return fmt.Errorf("crm: lock lead: %w", err)
		}
		n, err := q.CountLeadContacts(ctx, db.CountLeadContactsParams{TenantID: ids[1], LeadID: ids[2]})
		if err != nil {
			return fmt.Errorf("crm: count contacts: %w", err)
		}
		if n >= contactperson.MaxPerLead {
			return contactperson.ErrTooMany
		}
		return q.InsertLeadContact(ctx, db.InsertLeadContactParams{
			ID: ids[0], TenantID: ids[1], LeadID: ids[2], Name: s.Details.Name, Role: s.Details.Role,
			PhoneE164: s.Details.PhoneE164, Email: s.Details.Email, Active: s.Active,
			CreatedAt: pgconv.PgRequiredTimestamp(s.CreatedAt), UpdatedAt: pgconv.PgRequiredTimestamp(s.UpdatedAt),
		})
	})
}

// UpdateByID satisfies [contactperson.Repository].
func (r *LeadContactRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID, id contactperson.ID, update func(*contactperson.Contact) (bool, error)) error {
	ids, err := uuids(tenantID.String(), leadID.String(), id.String())
	if err != nil {
		return err
	}
	return runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).GetLeadContactForUpdate(ctx, db.GetLeadContactForUpdateParams{TenantID: ids[0], LeadID: ids[1], ID: ids[2]})
		if errors.Is(err, pgx.ErrNoRows) {
			return contactperson.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("crm contact repo: load: %w", err)
		}
		c := rowToContact(row)
		changed, err := update(c)
		if err != nil || !changed {
			return err
		}
		s := c.Snapshot()
		return r.q.WithTx(tx).UpdateLeadContact(ctx, db.UpdateLeadContactParams{
			TenantID: ids[0], ID: ids[2], Name: s.Details.Name, Role: s.Details.Role, PhoneE164: s.Details.PhoneE164,
			Email: s.Details.Email, Active: s.Active, UpdatedAt: pgconv.PgRequiredTimestamp(s.UpdatedAt),
		})
	})
}

// ListByLead satisfies [contactperson.Repository].
func (r *LeadContactRepository) ListByLead(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID) ([]*contactperson.Contact, error) {
	ids, err := uuids(tenantID.String(), leadID.String())
	if err != nil {
		return nil, err
	}
	var out []*contactperson.Contact
	err = runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListLeadContacts(ctx, db.ListLeadContactsParams{TenantID: ids[0], LeadID: ids[1]})
		if err != nil {
			return fmt.Errorf("crm contact repo: list: %w", err)
		}
		for _, row := range rows {
			out = append(out, rowToContact(row))
		}
		return nil
	})
	return out, err
}

func rowToContact(row db.CrmLeadContact) *contactperson.Contact {
	return contactperson.UnmarshalFromDB(contactperson.Snapshot{
		ID:       contactperson.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID: tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		LeadID:   crmlead.ID(pgconv.UUIDFromPg(row.LeadID).String()),
		Details:  contactperson.Details{Name: row.Name, Role: row.Role, PhoneE164: row.PhoneE164, Email: row.Email},
		Active:   row.Active, CreatedAt: pgconv.TimeFromPg(row.CreatedAt), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
	})
}

// LeadLicenceRepository is the pgx/sqlc-backed [leadlicence.Repository].
type LeadLicenceRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewLeadLicenceRepository wires the repository.
func NewLeadLicenceRepository(pool *pgxpool.Pool, tx *pg.Transactor) *LeadLicenceRepository {
	return &LeadLicenceRepository{tx: tx, q: db.New(pool)}
}

// UpdateByID satisfies [leadlicence.Repository]. The lead's row lock serialises writers of its set.
func (r *LeadLicenceRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID, update func(*leadlicence.Set) (bool, error)) error {
	ids, err := uuids(tenantID.String(), leadID.String())
	if err != nil {
		return err
	}
	return runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if _, err := q.GetCrmLeadByIDForUpdate(ctx, ids[1]); errors.Is(err, pgx.ErrNoRows) {
			return crmlead.ErrNotFound
		} else if err != nil {
			return fmt.Errorf("crm licence repo: lock lead: %w", err)
		}
		stored, err := listLicences(ctx, q, ids)
		if err != nil {
			return err
		}
		set, err := leadlicence.NewSet(tenantID, leadID)
		if err != nil {
			return err
		}
		if len(stored) > 0 {
			set = leadlicence.UnmarshalFromDB(tenantID, leadID, stored)
		}
		changed, err := update(set)
		if err != nil || !changed {
			return err
		}
		now := time.Now()
		for _, ev := range set.PullEvents() {
			now = ev.At
			mapped, err := mapDomainEvents([]any{ev})
			if err != nil {
				return fmt.Errorf("crm licence repo: map events: %w", err)
			}
			if err := writeOutboxEvents(ctx, tx, uuid.UUID(ids[0].Bytes), mapped); err != nil {
				return err
			}
		}
		for _, l := range set.Changed() {
			if err := q.UpsertLeadLicence(ctx, db.UpsertLeadLicenceParams{
				TenantID: ids[0], LeadID: ids[1], Number: l.Number, Forms: l.Forms, ValidFrom: pgDatePtr(l.ValidFrom),
				ValidTo: pgDatePtr(l.ValidTo), Active: l.Active, CreatedAt: pgconv.PgRequiredTimestamp(now),
			}); err != nil {
				return fmt.Errorf("crm licence repo: upsert: %w", err)
			}
		}
		return nil
	})
}

// ListByLead satisfies [leadlicence.Repository].
func (r *LeadLicenceRepository) ListByLead(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID) ([]leadlicence.Licence, error) {
	ids, err := uuids(tenantID.String(), leadID.String())
	if err != nil {
		return nil, err
	}
	var out []leadlicence.Licence
	err = runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) (err error) {
		out, err = listLicences(ctx, r.q.WithTx(tx), ids)
		return err
	})
	return out, err
}

func listLicences(ctx context.Context, q *db.Queries, ids []pgtype.UUID) ([]leadlicence.Licence, error) {
	rows, err := q.ListLeadLicences(ctx, db.ListLeadLicencesParams{TenantID: ids[0], LeadID: ids[1]})
	if err != nil {
		return nil, fmt.Errorf("crm licence repo: list: %w", err)
	}
	out := make([]leadlicence.Licence, len(rows))
	for i, row := range rows {
		out[i] = leadlicence.Licence{Number: row.Number, Forms: row.Forms, ValidFrom: datePtr(row.ValidFrom), ValidTo: datePtr(row.ValidTo), Active: row.Active}
	}
	return out, nil
}

func pgDatePtr(t *time.Time) pgtype.Date {
	if t == nil {
		return pgtype.Date{}
	}
	return pgconv.PgDate(*t)
}

func datePtr(d pgtype.Date) *time.Time {
	if !d.Valid {
		return nil
	}
	t := d.Time
	return &t
}

var (
	_ contactperson.Repository = (*LeadContactRepository)(nil)
	_ leadlicence.Repository   = (*LeadLicenceRepository)(nil)
)
