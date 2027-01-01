package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// DrugLicenceExpiringV1 — an active drug licence of the company is near or past its last valid day.
// The daily scan repeats it while the licence is inside the window; consumers act once per ValidTo
// and Expired.
//
// Wire alias: `identity.drug_licence_expiring.v1`. Tenant-scoped.
type DrugLicenceExpiringV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	LicenceID     uuid.UUID `json:"licence_id"`
	Number        string    `json:"number"`
	ValidTo       time.Time `json:"valid_to"`
	Expired       bool      `json:"expired"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

var (
	_ TenantScoped = DrugLicenceExpiringV1{}
	_              = register(DrugLicenceExpiringV1{})
)

// Topic returns the canonical wire alias.
func (DrugLicenceExpiringV1) Topic() string { return "identity.drug_licence_expiring.v1" }

// OccurredAt returns when the scan saw the licence.
func (e DrugLicenceExpiringV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e DrugLicenceExpiringV1) TenantID() uuid.UUID { return e.TenantIDClaim }
