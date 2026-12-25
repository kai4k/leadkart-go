package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// EmployeeDocumentAddedV1 — a document was attached to a member. No title, file name or content is on
// the wire. Wire alias: `identity.employee_document_added.v1`. Tenant-scoped.
type EmployeeDocumentAddedV1 struct {
	DocumentID    uuid.UUID `json:"document_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	MembershipID  uuid.UUID `json:"membership_id"`
	Kind          string    `json:"kind"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (EmployeeDocumentAddedV1) Topic() string { return "identity.employee_document_added.v1" }

// OccurredAt returns the domain timestamp.
func (e EmployeeDocumentAddedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID returns the owning tenant.
func (e EmployeeDocumentAddedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// EmployeeDocumentArchivedV1 — a member's document was archived.
// Wire alias: `identity.employee_document_archived.v1`. Tenant-scoped.
type EmployeeDocumentArchivedV1 struct {
	DocumentID    uuid.UUID `json:"document_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	MembershipID  uuid.UUID `json:"membership_id"`
	Kind          string    `json:"kind"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (EmployeeDocumentArchivedV1) Topic() string { return "identity.employee_document_archived.v1" }

// OccurredAt returns the domain timestamp.
func (e EmployeeDocumentArchivedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID returns the owning tenant.
func (e EmployeeDocumentArchivedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = EmployeeDocumentAddedV1{}
	_ TenantScoped = EmployeeDocumentArchivedV1{}

	_ = register(EmployeeDocumentAddedV1{})
	_ = register(EmployeeDocumentArchivedV1{})
)
