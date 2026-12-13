package integrationevents

import (
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// MembersImportedV1 — one committed chunk of a team import (plan 2026-12-07): the import-log and
// inbox fact, [bulkimport.ChunkFacts] and nothing else. The members it created are
// [MembersRegisteredV1], recorded by the aggregates and drained in the same transaction, so a
// manual add and an import publish the same fact (design 2026-12-12 §4.8). One event per chunk,
// never one per member. Wire alias: `identity.members_imported.v1`. Tenant-scoped.
type MembersImportedV1 struct {
	bulkimport.ChunkFacts
	TenantIDClaim uuid.UUID `json:"tenant_id"`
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
