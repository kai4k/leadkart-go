package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// ProductUpdatedV1 — one or more Product fields changed. ChangedFields
// lists the wire-stable snake_case names (sorted alphabetically) so
// downstream consumers can decide whether to refetch.
type ProductUpdatedV1 struct {
	ProductID             uuid.UUID `json:"product_id"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	ChangedFields         []string  `json:"changed_fields"`
	UpdatedAt             time.Time `json:"updated_at"`
	UpdatedByMembershipID uuid.UUID `json:"updated_by_membership_id"`
	OccurredAtUTC         time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (ProductUpdatedV1) Topic() string { return "inventory.product_updated.v1" }

// OccurredAt returns the domain timestamp.
func (e ProductUpdatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e ProductUpdatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// ProductCorrectedV1 — a product's HSN code, pack size or dosage form was corrected.
type ProductCorrectedV1 struct {
	ProductID             uuid.UUID `json:"product_id"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	ChangedFields         []string  `json:"changed_fields"`
	Reason                string    `json:"reason"`
	CorrectedByMembership uuid.UUID `json:"corrected_by_membership_id"`
	OccurredAtUTC         time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (ProductCorrectedV1) Topic() string { return "inventory.product_corrected.v1" }

// OccurredAt returns the domain timestamp.
func (e ProductCorrectedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e ProductCorrectedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// ProductDeactivatedV1 — a Product's `is_active` flag transitioned to
// false. The Product remains visible to admins + report queries +
// historical-order lookups; it is no longer offered on new-order forms
// or product pickers. Products are never deleted (ADR 0073); see ProductReactivatedV1.
type ProductDeactivatedV1 struct {
	ProductID                 uuid.UUID `json:"product_id"`
	TenantIDClaim             uuid.UUID `json:"tenant_id"`
	DeactivatedAt             time.Time `json:"deactivated_at"`
	DeactivatedByMembershipID uuid.UUID `json:"deactivated_by_membership_id"`
	OccurredAtUTC             time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (ProductDeactivatedV1) Topic() string { return "inventory.product_deactivated.v1" }

// OccurredAt returns the domain timestamp.
func (e ProductDeactivatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e ProductDeactivatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// ProductReactivatedV1 — an inactive Product became active again. Consumers may offer it again
// on pickers. Products are never deleted (ADR 0073): the lifecycle is active <-> inactive.
type ProductReactivatedV1 struct {
	ProductID                 uuid.UUID `json:"product_id"`
	TenantIDClaim             uuid.UUID `json:"tenant_id"`
	ReactivatedAt             time.Time `json:"reactivated_at"`
	ReactivatedByMembershipID uuid.UUID `json:"reactivated_by_membership_id"`
	OccurredAtUTC             time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (ProductReactivatedV1) Topic() string { return "inventory.product_reactivated.v1" }

// OccurredAt returns the domain timestamp.
func (e ProductReactivatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e ProductReactivatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// Compile-time + runtime registration.
var (
	_ TenantScoped = ProductUpdatedV1{}
	_ TenantScoped = ProductCorrectedV1{}
	_ TenantScoped = ProductDeactivatedV1{}
	_ TenantScoped = ProductReactivatedV1{}

	_ = register(ProductUpdatedV1{})
	_ = register(ProductCorrectedV1{})
	_ = register(ProductDeactivatedV1{})
	_ = register(ProductReactivatedV1{})
)
