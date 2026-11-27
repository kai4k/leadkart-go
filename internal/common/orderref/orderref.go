// Package orderref is how a module that holds only an order's id (Dispatch keeps order_id on each
// consignment note) learns the order's human number ("SO-0412", LB-8) without reading the Orders schema:
// the numbers of a page of orders in one batched call (RW2-2).
//
// It is the order twin of [leadcontact]: the Orders adapter implements it, the composition root hands it
// to the module that asks. The read is tenant-scoped and answers only for ids the caller already holds
// (rows its scope has admitted), so it reveals nothing the caller could not see.
package orderref

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// NumberReader answers the human numbers of orders.
type NumberReader interface {
	// NumberDisplays returns the display number of each order id that exists in the tenant, keyed by
	// the id; unknown ids are absent. One round trip whatever the number of ids.
	NumberDisplays(ctx context.Context, tenantID tenancy.ID, orderIDs []string) (map[string]string, error)
}
