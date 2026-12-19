package permissionrequest

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// QueueFilter is what the approver queue is narrowed and ordered by. The zero value is the whole tenant, oldest first.
type QueueFilter struct {
	// ReportsTo, when non-zero, keeps only the requests of members whose manager is that membership (the queue of a
	// manager below the Admin tier, so it does not scan requests it can never decide).
	ReportsTo membership.ID
	// Requesters, when not empty, keeps only those members' requests.
	Requesters []membership.ID
	// CreatedFrom (inclusive) and CreatedBefore (exclusive) bound when the request was made; nil is no bound.
	CreatedFrom, CreatedBefore *time.Time
	// NewestFirst orders (created_at DESC, id DESC) instead of ascending.
	NewestFirst bool
}

// Sort is the applied order in the list grammar, which the queue's cursor is bound to.
func (f QueueFilter) Sort() string {
	if f.NewestFirst {
		return "created:desc"
	}
	return "created:asc"
}
