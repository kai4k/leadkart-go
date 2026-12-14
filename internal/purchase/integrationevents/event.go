// Package integrationevents holds the framework-neutral Purchase integration-event vocabulary per
// ADR 0008. Records here are the wire-stable shape, `purchase.{event}.v{N}`, published to the
// Watermill `purchase.events` topic by the outbox forwarder.
//
// Purchase publishes one event per fact (design 2026-12-12 §4.6), with no discriminator field:
//
//   - purchase.suppliers_registered.v1 — suppliers registered (batched: one item by hand, N by import);
//     purchase.supplier_{updated,deactivated,reactivated}.v1
//   - purchase.material_{registered,updated,deactivated,reactivated,stock_moved}.v1
//   - purchase.po_{drafted,edited,placed,received,short_closed,cancelled}.v1
//   - purchase.goods_received.v1, purchase.goods_receipt_billed.v1
//   - purchase.bill_{posted,variance_accepted,paid,debited,payment_reversed,debit_reversed}.v1
//   - purchase.supplier_paid.v1, purchase.payment_cancelled.v1
//   - purchase.credit_applied.v1, purchase.credit_application_reversed.v1 — a supplier's credit (money on
//     account, an opening credit, a bill-less debit note) set against what is owed, and its undoing
//   - purchase.debit_note_issued.v1, purchase.credit_note_recorded.v1
//   - purchase.job_work_{sent,received}.v1
//   - purchase.order_overdue.v1, purchase.bill_due.v1 — the daily scan
//   - purchase.opening_payables_posted.v1 — opening payables posted (batched: N by import)
//   - purchase.suppliers_imported.v1, purchase.opening_payables_imported.v1 — one committed chunk of a
//     workbook import (ADR 0081): its claims, to-fix rows and retried rows, the Import inbox's feed
//
// Purchase consumes companysettings.policy_changed.v1 / policy_republished.v1 (its replica of the commerce
// policy) and imports.held_rows_released.v1 (the rows of its kinds that a landed parent released). Stock
// moves through Inventory's own command inside the same transaction (a bridge at the composition root), so
// Inventory publishes its own stock_movement_logged event.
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
