package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/webenquiry"
)

// WebEnquiryRepository is the pgx/sqlc-backed [webenquiry.Repository]: append-only.
type WebEnquiryRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewWebEnquiryRepository wires the repository.
func NewWebEnquiryRepository(pool *pgxpool.Pool, tx *pg.Transactor) *WebEnquiryRepository {
	return &WebEnquiryRepository{tx: tx, q: db.New(pool)}
}

var _ webenquiry.Repository = (*WebEnquiryRepository)(nil)

// Add satisfies [webenquiry.Repository].
func (r *WebEnquiryRepository) Add(ctx context.Context, e *webenquiry.Enquiry) error {
	ids, err := pgconv.ParseUUIDs("id", []string{string(e.ID()), e.TenantID().String(), e.LeadID().String()})
	if err != nil {
		return fmt.Errorf("crm web enquiry repo: %w", err)
	}
	s := e.Submission()
	return runInTx(ctx, r.tx, e.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.q.WithTx(tx).InsertWebEnquiry(ctx, db.InsertWebEnquiryParams{
			ID: ids[0], TenantID: ids[1], LeadID: ids[2], ContactName: s.Name, PhoneE164: s.Phone, City: s.City,
			Pincode: s.Pincode, Message: s.Message, ExistingLead: e.ExistingLead(), ReceivedAt: pgconv.PgRequiredTimestamp(e.ReceivedAt()),
		}); err != nil {
			return fmt.Errorf("crm web enquiry repo: insert: %w", err)
		}
		return nil
	})
}

// ListPage satisfies [webenquiry.Repository].
func (r *WebEnquiryRepository) ListPage(ctx context.Context, tenantID tenancy.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*webenquiry.Enquiry], error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return pagination.Page[*webenquiry.Enquiry]{}, fmt.Errorf("crm web enquiry repo: %w", err)
	}
	return pg.KeysetPage(ctx, r.tx, tenantID, pageSize, pagination.ListCrmWebEnquiries,
		func(ctx context.Context, tx pgx.Tx, limit int32) ([]db.CrmWebEnquiry, error) {
			return r.q.WithTx(tx).ListWebEnquiriesPage(ctx, db.ListWebEnquiriesPageParams{
				TenantID: tid, CursorReceivedAt: pgconv.PgTimestamp(cursor.SortValue), CursorID: uuidParamOpt(cursor.ID), PageSize: limit,
			})
		},
		func(row db.CrmWebEnquiry) *webenquiry.Enquiry {
			// an enquiry is stored only with consent
			sub := webenquiry.Submission{Name: row.ContactName, Phone: row.PhoneE164, City: row.City, Pincode: row.Pincode, Message: row.Message, Consent: true}
			return webenquiry.UnmarshalFromDB(webenquiry.ID(pgconv.UUIDFromPg(row.ID).String()), tenantID,
				crmlead.ID(pgconv.UUIDFromPg(row.LeadID).String()), sub, row.ExistingLead, pgconv.TimeFromPg(row.ReceivedAt))
		},
		func(e *webenquiry.Enquiry) pagination.Cursor {
			return pagination.Cursor{SortValue: e.ReceivedAt(), ID: string(e.ID())}
		})
}
