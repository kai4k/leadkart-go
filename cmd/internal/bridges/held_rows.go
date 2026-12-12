package bridges

import (
	"context"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	importsquery "github.com/leadkart/leadkart-go/internal/imports/app/query"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// HeldRows binds every owning module's HeldRowReader (CRM, Inventory, Orders and Purchase declare the
// same one-method port) to the imports module's GetHeldRowHandler. A row the inbox does not hold answers
// [bulkimport.ErrHeldRowNotFound] (the query wraps it) and only such a row: any other failure stays
// another error, so a retry route answers 500 and a release is redelivered, never skipped as stale.
type HeldRows struct {
	Query importsquery.GetHeldRowHandler
}

// HeldRow answers the held row of the company.
func (b HeldRows) HeldRow(ctx context.Context, tenantID tenant.ID, rowID uuid.UUID) (bulkimport.HeldRowView, error) {
	return b.Query.Handle(ctx, importsquery.GetHeldRowQuery{TenantID: tenantID, RowID: inbox.ID(rowID.String())})
}
