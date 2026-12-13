package openingpayable

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every opening payable domain event satisfies.
type Event interface{ isOpeningPayableEvent() }

// Registered — an opening payable was posted: what the company owed a supplier at the cut-over entered
// the books. Origin is the import and the row's key; nil for an entry no import landed. The adapter that
// drains a transaction batches the Registered events of one import chunk into one
// OpeningPayablesPostedV1 (design 2026-12-12 §4.8). A payment's allocation records no event: the
// allocating payment's own event is that change's event.
type Registered struct {
	PayableID  ID
	TenantID   tenant.ID
	SupplierID string
	OpenPaise  int64
	Origin     *bulkimport.Origin
	At         time.Time
}

func (Registered) isOpeningPayableEvent() {}
