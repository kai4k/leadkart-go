package supplier

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every supplier domain event satisfies.
type Event interface{ isSupplierEvent() }

// Source says how a supplier came to be registered: the closed list of [Registered.Source].
type Source string

// The sources of a registered supplier.
const (
	// SourceManual is a supplier a member entered by hand.
	SourceManual Source = "manual"
	// SourceImport is a supplier a workbook import landed.
	SourceImport Source = "import"
)

// Registered — a supplier was registered, by hand ([New]) or by a workbook import ([NewImported]).
// Origin is the import and the row's key; nil for a supplier made by hand. The adapter that drains a
// transaction batches the Registered events of one write into one integration event.
type Registered struct {
	SupplierID ID
	TenantID   tenant.ID
	Source     Source
	Origin     *bulkimport.Origin
	Kind       Kind
	At         time.Time
}

func (Registered) isSupplierEvent() {}

// Updated — a supplier's details were changed.
type Updated struct {
	SupplierID ID
	TenantID   tenant.ID
	At         time.Time
}

func (Updated) isSupplierEvent() {}

// Deactivated — a supplier was made inactive.
type Deactivated struct {
	SupplierID ID
	TenantID   tenant.ID
	At         time.Time
}

func (Deactivated) isSupplierEvent() {}

// Reactivated — an inactive supplier was made active again.
type Reactivated struct {
	SupplierID ID
	TenantID   tenant.ID
	At         time.Time
}

func (Reactivated) isSupplierEvent() {}
