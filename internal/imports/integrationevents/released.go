package integrationevents

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// HeldRowsReleasedV1 — a retry landed keys that open inbox rows wait for: the rows of one kind and
// one import (at most [bulkimport.MaxRows]), each at the version the inbox read, for the kind's owning
// module to retry under a chunk id derived from ReleaseID (design 2026-12-12 §4.2.3, the cascade).
// CascadeKinds are the kinds the releasing retry's caller may import; the next level of the cascade
// keeps to them.
//
// Wire alias: `imports.held_rows_released.v1`. Tenant-scoped.
type HeldRowsReleasedV1 struct {
	ReleaseID     uuid.UUID        `json:"release_id"`
	TenantIDClaim uuid.UUID        `json:"tenant_id"`
	ImportID      uuid.UUID        `json:"import_id"`
	Kind          string           `json:"kind"`
	Actor         bulkimport.Actor `json:"actor"`
	CascadeKinds  []string         `json:"cascade_kinds"`
	Rows          []ReleasedRow    `json:"rows"`
	OccurredAtUTC time.Time        `json:"occurred_at_utc"`
}

// ReleasedRow is one released row: the held row at the version the inbox read, its key and its
// payload (the row as sent, or as last edited).
type ReleasedRow struct {
	RowID     uuid.UUID       `json:"row_id"`
	Version   int64           `json:"version"`
	SourceKey string          `json:"source_key"`
	Payload   json.RawMessage `json:"payload"`
}

var (
	_ TenantScoped = HeldRowsReleasedV1{}
	_              = register(HeldRowsReleasedV1{})
)

// Topic returns the canonical wire alias.
func (HeldRowsReleasedV1) Topic() string { return "imports.held_rows_released.v1" }

// OccurredAt returns the domain timestamp.
func (e HeldRowsReleasedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e HeldRowsReleasedV1) TenantID() uuid.UUID { return e.TenantIDClaim }
