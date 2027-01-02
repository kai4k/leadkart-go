package webenquiry

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// ID names an enquiry.
type ID string

// Enquiry is a stored submission: the lead it belongs to, and whether that lead was already held.
type Enquiry struct {
	id           ID
	tenantID     tenancy.ID
	leadID       crmlead.ID
	submission   Submission
	existingLead bool
	receivedAt   time.Time
}

// New records a validated submission against the lead it belongs to.
func New(id ID, tenantID tenancy.ID, leadID crmlead.ID, sub Submission, existingLead bool, now time.Time) (*Enquiry, error) {
	for field, v := range map[string]string{"id": string(id), "tenant_id": tenantID.String(), "lead_id": leadID.String()} {
		if err := fieldcheck.UUID(ErrInvalid, field, v); err != nil {
			return nil, err
		}
	}
	if !sub.Consent || now.IsZero() {
		return nil, fmt.Errorf("%w: consent and now required", ErrInvalid)
	}
	return &Enquiry{id: id, tenantID: tenantID, leadID: leadID, submission: sub, existingLead: existingLead, receivedAt: now}, nil
}

// UnmarshalFromDB rehydrates a stored enquiry.
func UnmarshalFromDB(id ID, tenantID tenancy.ID, leadID crmlead.ID, sub Submission, existingLead bool, receivedAt time.Time) *Enquiry {
	return &Enquiry{id: id, tenantID: tenantID, leadID: leadID, submission: sub, existingLead: existingLead, receivedAt: receivedAt}
}

// ID is the enquiry's identity.
func (e *Enquiry) ID() ID { return e.id }

// TenantID is the company.
func (e *Enquiry) TenantID() tenancy.ID { return e.tenantID }

// LeadID is the lead it belongs to.
func (e *Enquiry) LeadID() crmlead.ID { return e.leadID }

// Submission is what the stranger sent.
func (e *Enquiry) Submission() Submission { return e.submission }

// ExistingLead is whether the company already held the phone.
func (e *Enquiry) ExistingLead() bool { return e.existingLead }

// ReceivedAt is when it arrived.
func (e *Enquiry) ReceivedAt() time.Time { return e.receivedAt }

// Repository keeps a company's enquiries.
//
// arch-test:append-only table=crm.web_enquiries — an enquiry is stored once and never changed (ADR 0071).
type Repository interface {
	Add(ctx context.Context, e *Enquiry) error

	// ListPage is the company's enquiries, newest first.
	ListPage(ctx context.Context, tenantID tenancy.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*Enquiry], error)
}
