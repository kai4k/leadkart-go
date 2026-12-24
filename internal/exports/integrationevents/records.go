package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// ExportRequestedV1 asks the worker to build one export.
type ExportRequestedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	ExportID      uuid.UUID `json:"export_id"`
	OccurredAtUTC time.Time `json:"occurred_at"`
}

// ExportReadyV1 says the whole file can be downloaded.
type ExportReadyV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	ExportID      uuid.UUID `json:"export_id"`
	MembershipID  uuid.UUID `json:"membership_id"`
	Name          string    `json:"name"`
	Format        string    `json:"format"`
	FileName      string    `json:"file_name"`
	RowCount      int       `json:"row_count"`
	ReadyAtUTC    time.Time `json:"ready_at"`
}

// ExportFailedV1 says the export was given up.
type ExportFailedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	ExportID      uuid.UUID `json:"export_id"`
	MembershipID  uuid.UUID `json:"membership_id"`
	Name          string    `json:"name"`
	Format        string    `json:"format"`
	OccurredAtUTC time.Time `json:"occurred_at"`
}

var (
	_ = register(ExportRequestedV1{})
	_ = register(ExportReadyV1{})
	_ = register(ExportFailedV1{})

	_ TenantScoped = ExportRequestedV1{}
	_ TenantScoped = ExportReadyV1{}
	_ TenantScoped = ExportFailedV1{}
)

// Topic returns the wire alias.
func (ExportRequestedV1) Topic() string { return "exports.export_requested.v1" }

// OccurredAt returns when it was asked.
func (e ExportRequestedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID returns the company.
func (e ExportRequestedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// Topic returns the wire alias.
func (ExportReadyV1) Topic() string { return "exports.export_ready.v1" }

// OccurredAt returns when the file became ready.
func (e ExportReadyV1) OccurredAt() time.Time { return e.ReadyAtUTC }

// TenantID returns the company.
func (e ExportReadyV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// Topic returns the wire alias.
func (ExportFailedV1) Topic() string { return "exports.export_failed.v1" }

// OccurredAt returns when the export was given up.
func (e ExportFailedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID returns the company.
func (e ExportFailedV1) TenantID() uuid.UUID { return e.TenantIDClaim }
