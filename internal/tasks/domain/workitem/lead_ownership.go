package workitem

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LeadOwnerTracker is the Tasks side's per-lead watermark of the lead-assigned events it has applied
// (ADR 0076 W7). Those events are delivered at least once and can arrive out of order (a dead-letter
// replay), so "move the lead's tasks from A to B" alone is unsafe: a stale A-to-B event replayed
// after B-to-C would hand C's tasks back to B. The watermark remembers who holds the lead NOW and
// when that assignment happened.
type LeadOwnerTracker interface {
	// Advance records that the lead was assigned to assignee at the given time, unless a newer
	// assignment is already recorded, and returns who holds the lead now by the watermark: assignee
	// when this event is the newest, the newer holder when it is stale. Equal times keep the
	// recorded holder (the first one applied wins a tie).
	Advance(ctx context.Context, tenantID tenant.ID, leadID, assignee string, at time.Time) (current string, err error)
}
