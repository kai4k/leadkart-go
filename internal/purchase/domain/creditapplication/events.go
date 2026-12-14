package creditapplication

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every credit application domain event satisfies.
type Event interface{ isCreditApplicationEvent() }

// One event per fact (ADR 0083): each type names one thing that happened.

// AppliedItem is one application of an [Applied] write.
type AppliedItem struct {
	ApplicationID ID
	TargetKind    TargetKind
	TargetID      string
	AmountPaise   int64
}

// Applied — credit of one source was set against one or more targets of the same supplier (Items in the
// order the write named them).
type Applied struct {
	TenantID   tenant.ID
	PartyID    string
	SourceKind SourceKind
	SourceID   string
	Items      []AppliedItem
	At         time.Time
}

func (Applied) isCreditApplicationEvent() {}

// Reversed — an application was undone: its amount went back to the source and onto the target again.
type Reversed struct {
	TenantID      tenant.ID
	ApplicationID ID
	ReversalID    ID
	PartyID       string
	SourceKind    SourceKind
	SourceID      string
	TargetKind    TargetKind
	TargetID      string
	AmountPaise   int64
	Reason        string
	At            time.Time
}

func (Reversed) isCreditApplicationEvent() {}
