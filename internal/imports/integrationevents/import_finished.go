package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// ImportFinishedV1 — an import's last chunk committed. ActorMembershipID is the member who ran it,
// zero when LeadKart staff did.
//
// Wire alias: `imports.import_finished.v1`. Tenant-scoped.
type ImportFinishedV1 struct {
	TenantIDClaim     uuid.UUID `json:"tenant_id"`
	ImportID          uuid.UUID `json:"import_id"`
	Kind              string    `json:"kind"`
	FileName          string    `json:"file_name"`
	ActorMembershipID uuid.UUID `json:"actor_membership_id,omitzero"`
	OccurredAtUTC     time.Time `json:"occurred_at_utc"`
}

var (
	_ TenantScoped = ImportFinishedV1{}
	_              = register(ImportFinishedV1{})
)

// Topic returns the canonical wire alias.
func (ImportFinishedV1) Topic() string { return "imports.import_finished.v1" }

// OccurredAt returns the domain timestamp.
func (e ImportFinishedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e ImportFinishedV1) TenantID() uuid.UUID { return e.TenantIDClaim }
