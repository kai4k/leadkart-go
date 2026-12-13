package query

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The read models the query handlers load consignment notes through (a one-method model is a …Loader).
// Each names only the one read its handler makes, so a handler cannot reach the Repository's writes;
// the pg repository binds to them at the composition root (TestArch_QueryHandlersReadThroughReadModels).

// ConsignmentNoteLoader loads one consignment note.
type ConsignmentNoteLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id consignmentnote.ID) (*consignmentnote.ConsignmentNote, error)
}

// OrderConsignmentNoteLoader loads the (zero or one) consignment note attached to an order.
type OrderConsignmentNoteLoader interface {
	GetByOrderID(ctx context.Context, tenantID tenant.ID, orderID consignmentnote.OrderID) (*consignmentnote.ConsignmentNote, error)
}
