// Package integrationevents holds the framework-neutral Imports integration-event vocabulary (ADR 0008,
// design 2026-12-12 §4.2.3). Wire-stable shape: `imports.{event}.v{N}`, published to the
// `imports.events` topic by the outbox forwarder.
//
// Imports publishes:
//
//   - imports.held_rows_released.v1 — a retry landed keys that open inbox rows of the cascade kinds
//     wait for; the owning module of the rows' kind retries them (one event per kind, import and at
//     most [bulkimport.MaxRows] rows).
//   - imports.import_finished.v1 — an import's last chunk committed.
//
// Imports consumes every per-row kind's chunk event (`<module>.<kind>_imported.v1`).
package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// Topic is the canonical Watermill destination for ALL Imports integration events.
const Topic = "imports.events"

// Event is the marker interface every Imports integration-event record satisfies.
type Event interface {
	Topic() string
	OccurredAt() time.Time
}

// TenantScoped is the marker for events that belong to ONE tenant. Every Imports event is
// TenantScoped.
type TenantScoped interface {
	Event
	TenantID() uuid.UUID
}
