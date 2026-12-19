package product

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker interface for product domain events.
// Sealed via the unexported isProductEvent(); only types in this package satisfy it.
// Wire concerns (topic, V1 alias) live in internal/inventory/integrationevents per Vernon IDDD ch.8.
type Event interface {
	isProductEvent()
}

// The ways a product comes to exist (Registered.Source). Closed list: the wire names them.
const (
	SourceManual = "manual" // created by hand ([New])
	SourceImport = "import" // landed by a workbook import ([NewImported])
)

// Registered fires when a product comes to exist, on either path ([New] and [NewImported]): the one
// fact "a product was registered", whatever made it. ActorID is the creating membership (zero when
// a LeadKart operator imported it: the author is then the operator person, who has no membership).
// Origin is the import and source key an imported product carries; zero for one made by hand.
type Registered struct {
	ProductID ID
	TenantID  tenant.ID
	ActorID   membership.ID
	Source    string
	Origin    bulkimport.Origin
	At        time.Time
}

func (Registered) isProductEvent() {}

// UpdatedEvent fires when [Product.Update] mutates one or more fields.
// ChangedFields holds snake_case wire-stable identifiers, sorted alphabetically.
type UpdatedEvent struct {
	ProductID     ID
	TenantID      tenant.ID
	ActorID       membership.ID
	ChangedFields []string
	At            time.Time
}

func (UpdatedEvent) isProductEvent() {}

// CorrectedEvent fires on [Product.Correct]. ChangedFields is sorted. Maps to ProductCorrectedV1.
type CorrectedEvent struct {
	ProductID     ID
	TenantID      tenant.ID
	ActorID       membership.ID
	ChangedFields []string
	Reason        string
	At            time.Time
}

func (CorrectedEvent) isProductEvent() {}

// DeactivatedEvent fires on [Product.Deactivate] when the product goes inactive. Maps to
// ProductDeactivatedV1.
type DeactivatedEvent struct {
	ProductID ID
	TenantID  tenant.ID
	ActorID   membership.ID
	At        time.Time
}

func (DeactivatedEvent) isProductEvent() {}

// ActivatedEvent fires on [Product.Activate] when an inactive product becomes active again.
// Maps to ProductReactivatedV1.
type ActivatedEvent struct {
	ProductID ID
	TenantID  tenant.ID
	ActorID   membership.ID
	At        time.Time
}

func (ActivatedEvent) isProductEvent() {}
