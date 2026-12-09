// Package integrationevents holds the framework-neutral Purchase integration-event vocabulary per
// ADR 0008. Records here are the wire-stable shape, `purchase.{event}.v{N}`, published to the
// Watermill `purchase.events` topic by the outbox forwarder.
//
// Purchase publishes:
//
//   - purchase.po_placed.v1            — a purchase order was sent to the supplier
//   - purchase.goods_received.v1       — a goods receipt was posted (stock came in)
//   - purchase.bill_posted.v1          — a supplier bill was entered (GST input recorded)
//   - purchase.supplier_paid.v1        — a supplier payment was recorded
//   - purchase.debit_note_issued.v1    — a debit note was issued (goods or value sent back)
//   - purchase.{supplier,material,purchase_order,goods_receipt,bill,debit_note,job_work}_changed.v1
//     — every other change of those documents, with the action named
//   - purchase.suppliers_imported.v1   — one committed chunk of a supplier import (ADR 0081)
//
// Purchase consumes nothing: it is driven by its own HTTP surface. Stock moves through Inventory's own
// command inside the same transaction (a bridge at the composition root), so Inventory publishes its
// own stock_movement_logged event.
package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// Topic is the canonical Watermill destination for ALL Purchase integration events.
const Topic = "purchase.events"

// Event is the marker interface every Purchase integration-event record satisfies.
type Event interface {
	Topic() string
	OccurredAt() time.Time
}

// TenantScoped is the marker for events that belong to ONE tenant. Every Purchase event is.
type TenantScoped interface {
	Event
	TenantID() uuid.UUID
}
