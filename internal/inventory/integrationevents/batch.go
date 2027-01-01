package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// BatchFilledV1 — a batch imported incomplete had missing fields filled (fill-only PATCH;
// workbook importer). FilledFields are the field codes set (expiry_date, mrp, purchase_price,
// manufacturer_name, manufacturing_licence_number, manufacture_date). Consumers: none yet;
// the outbox row is the audit trail of who completed the batch.
type BatchFilledV1 struct {
	BatchID              uuid.UUID `json:"batch_id"`
	ProductID            uuid.UUID `json:"product_id"`
	TenantIDClaim        uuid.UUID `json:"tenant_id"`
	FilledFields         []string  `json:"filled_fields"`
	FilledAt             time.Time `json:"filled_at"`
	FilledByMembershipID uuid.UUID `json:"filled_by_membership_id"`
	OccurredAtUTC        time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (BatchFilledV1) Topic() string { return "inventory.batch_filled.v1" }

// OccurredAt returns the domain timestamp.
func (e BatchFilledV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e BatchFilledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = BatchFilledV1{}

	_ = register(BatchFilledV1{})
)

// BatchCorrectedV1 — printed details of a batch that had not been reserved, sold or returned to its
// maker were corrected. ChangedFields are the field codes changed (batch_number, expiry_date,
// manufacture_date, mrp, manufacturer_name, manufacturing_licence_number). Consumers: none yet; the
// outbox row is the audit trail of who corrected what and why.
type BatchCorrectedV1 struct {
	BatchID               uuid.UUID `json:"batch_id"`
	ProductID             uuid.UUID `json:"product_id"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	ChangedFields         []string  `json:"changed_fields"`
	Reason                string    `json:"reason"`
	CorrectedByMembership uuid.UUID `json:"corrected_by_membership_id"`
	OccurredAtUTC         time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (BatchCorrectedV1) Topic() string { return "inventory.batch_corrected.v1" }

// OccurredAt returns the domain timestamp.
func (e BatchCorrectedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e BatchCorrectedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = BatchCorrectedV1{}

	_ = register(BatchCorrectedV1{})
)

// BatchBlockedV1 — a batch was blocked (recall): none of it is reserved, shipped or released until it
// is unblocked. Consumers: none yet; the outbox row is the audit trail of who blocked it and why.
type BatchBlockedV1 struct {
	BatchID             uuid.UUID `json:"batch_id"`
	ProductID           uuid.UUID `json:"product_id"`
	TenantIDClaim       uuid.UUID `json:"tenant_id"`
	Reason              string    `json:"reason"`
	BlockedByMembership uuid.UUID `json:"blocked_by_membership_id"`
	OccurredAtUTC       time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (BatchBlockedV1) Topic() string { return "inventory.batch_blocked.v1" }

// OccurredAt returns the domain timestamp.
func (e BatchBlockedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e BatchBlockedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// BatchUnblockedV1 — the block on a batch was lifted. The outbox row is the audit trail.
type BatchUnblockedV1 struct {
	BatchID               uuid.UUID `json:"batch_id"`
	ProductID             uuid.UUID `json:"product_id"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	Reason                string    `json:"reason"`
	UnblockedByMembership uuid.UUID `json:"unblocked_by_membership_id"`
	OccurredAtUTC         time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (BatchUnblockedV1) Topic() string { return "inventory.batch_unblocked.v1" }

// OccurredAt returns the domain timestamp.
func (e BatchUnblockedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e BatchUnblockedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = BatchBlockedV1{}
	_ TenantScoped = BatchUnblockedV1{}

	_ = register(BatchBlockedV1{})
	_ = register(BatchUnblockedV1{})
)
