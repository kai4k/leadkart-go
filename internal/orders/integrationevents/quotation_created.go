package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// QuotationCreatedV1 signals a quotation was made. Consumed by Analytics, which counts a member's quotations.
type QuotationCreatedV1 struct {
	QuotationID           string    `json:"quotation_id"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	CustomerLeadID        string    `json:"customer_lead_id"`
	CreatedByMembershipID string    `json:"created_by_membership_id"`
	CreatedAtUTC          time.Time `json:"created_at_utc"`
}

// TopicQuotationCreatedV1 is the canonical wire alias.
const TopicQuotationCreatedV1 = "orders.quotation_created.v1"

// Topic returns the canonical wire alias.
func (QuotationCreatedV1) Topic() string { return TopicQuotationCreatedV1 }

// OccurredAt returns the domain timestamp.
func (e QuotationCreatedV1) OccurredAt() time.Time { return e.CreatedAtUTC }

// TenantID satisfies [TenantScoped].
func (e QuotationCreatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = QuotationCreatedV1{}
	_              = register(QuotationCreatedV1{})
)
