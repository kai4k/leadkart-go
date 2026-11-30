package goodsreceipt

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every goods-receipt domain event satisfies.
type Event interface{ isGoodsReceiptEvent() }

// The actions a [ChangedEvent] names.
const (
	ActionPosted = "posted"
	ActionBilled = "billed"
)

// ChangedEvent fires when a receipt is posted and when a bill takes part of it.
type ChangedEvent struct {
	ReceiptID  ID
	TenantID   tenant.ID
	SupplierID string
	Action     string
	At         time.Time
}

func (ChangedEvent) isGoodsReceiptEvent() {}
