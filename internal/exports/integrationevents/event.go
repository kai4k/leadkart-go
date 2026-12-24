// Package integrationevents holds the Exports module's wire events (ADR 0008, ADR 0094):
// exports.export_requested.v1, exports.export_ready.v1 and exports.export_failed.v1, published to
// the exports.events topic.
package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// Topic is the destination of every Exports integration event.
const Topic = "exports.events"

// Event is the marker every Exports integration event satisfies.
type Event interface {
	Topic() string
	OccurredAt() time.Time
}

// TenantScoped marks an event that belongs to one company.
type TenantScoped interface {
	Event
	TenantID() uuid.UUID
}
