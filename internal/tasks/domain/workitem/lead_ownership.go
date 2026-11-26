package workitem

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LeadOwnerTracker is the Tasks side's per-lead watermark of the lead-assigned events it has applied
// (ADR 0076 W7). Those events are delivered at least once and can arrive out of order (a dead-letter
// replay), so "move the lead's tasks from A to B" alone is unsafe: a stale A-to-B event replayed
// after B-to-C would hand C's tasks back to B. The watermark remembers who holds the lead NOW and
// the lead's assignment version of that assignment: a fencing token CRM advances under the lead's
// row lock, so the order is exact whatever the clocks of the API servers say (review G4 final M-6).
type LeadOwnerTracker interface {
	// Advance records that the lead was assigned to assignee at the given assignment version,
	// unless a newer one is already recorded, and returns who holds the lead now by the watermark:
	// assignee when this event is the newest, the newer holder when it is stale. An equal version
	// keeps the recorded holder (a redelivery changes nothing).
	Advance(ctx context.Context, tenantID tenant.ID, leadID, assignee string, version int64) (current string, err error)
}
