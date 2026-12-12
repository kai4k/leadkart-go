package material

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every material domain event satisfies.
type Event interface{ isMaterialEvent() }

// One event per fact (design 2026-12-12 §4.6): each type names one thing that happened.

// Registered — a packing material was registered.
type Registered struct {
	MaterialID ID
	TenantID   tenant.ID
	At         time.Time
}

func (Registered) isMaterialEvent() {}

// Updated — a packing material's details were changed.
type Updated struct {
	MaterialID ID
	TenantID   tenant.ID
	At         time.Time
}

func (Updated) isMaterialEvent() {}

// Deactivated — a packing material was made inactive.
type Deactivated struct {
	MaterialID ID
	TenantID   tenant.ID
	At         time.Time
}

func (Deactivated) isMaterialEvent() {}

// Reactivated — an inactive packing material was made active again.
type Reactivated struct {
	MaterialID ID
	TenantID   tenant.ID
	At         time.Time
}

func (Reactivated) isMaterialEvent() {}

// StockMoved — a packing material's stock moved.
type StockMoved struct {
	MaterialID ID
	TenantID   tenant.ID
	At         time.Time
}

func (StockMoved) isMaterialEvent() {}
