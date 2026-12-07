package integrationevents

import (
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// MembersImportedV1 — one committed chunk of a team import (plan 2026-12-07): the members it
// created (Inactive, in the chunk's row order) and, per EXISTING ACTIVE member of the company the
// chunk placed reports under, how many (a manager created in the same chunk, or Inactive — switched
// off, or imported by an earlier chunk — is not counted: nobody is told about reports of a member
// who does not sign in yet). One event per chunk, never one per
// member. Wire alias: `identity.members_imported.v1`. Tenant-scoped.
type MembersImportedV1 struct {
	bulkimport.ChunkFacts
	TenantIDClaim  uuid.UUID            `json:"tenant_id"`
	MembershipIDs  []uuid.UUID          `json:"membership_ids"`
	ManagerReports []ManagerReportCount `json:"manager_reports,omitzero"`
}

// ManagerReportCount is one existing Active manager of [MembersImportedV1] (a field, not an event) and
// how many of the chunk's members now report to them.
type ManagerReportCount struct {
	ManagerMembershipID uuid.UUID `json:"manager_membership_id"`
	Count               int       `json:"count"`
}

// Topic returns the canonical wire alias.
func (MembersImportedV1) Topic() string { return "identity.members_imported.v1" }

// OccurredAt returns when the chunk committed.
func (e MembersImportedV1) OccurredAt() time.Time { return e.At }

// TenantID satisfies [TenantScoped].
func (e MembersImportedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// MemberImportRefusedV1 — a committed chunk of a team import was refused whole (a failing row,
// or the company changed under the commit): nothing was written; Failed says how many rows did
// not land. The import log keeps the refusal. Wire alias: `identity.member_import_refused.v1`.
// Tenant-scoped.
type MemberImportRefusedV1 struct {
	bulkimport.ChunkFacts
	TenantIDClaim uuid.UUID `json:"tenant_id"`
}

// Topic returns the canonical wire alias.
func (MemberImportRefusedV1) Topic() string { return "identity.member_import_refused.v1" }

// OccurredAt returns when the chunk was refused.
func (e MemberImportRefusedV1) OccurredAt() time.Time { return e.At }

// TenantID satisfies [TenantScoped].
func (e MemberImportRefusedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = MembersImportedV1{}
	_ TenantScoped = MemberImportRefusedV1{}

	_ = register(MembersImportedV1{})
	_ = register(MemberImportRefusedV1{})
)
