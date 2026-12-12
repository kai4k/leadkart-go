package bridges

import (
	"context"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// UnboundHeldRows is Purchase's held-row port until Task X1 binds it to the imports module's held-row
// query: it knows no row, so a retry answers 404 inbox_row_not_found (a commit is unaffected).
type UnboundHeldRows struct{}

var _ purchasecommand.HeldRowReader = UnboundHeldRows{}

// HeldRow answers [purchasecommand.ErrHeldRowNotFound]: no inbox is bound yet.
func (UnboundHeldRows) HeldRow(context.Context, tenant.ID, uuid.UUID) (bulkimport.HeldRowView, error) {
	return bulkimport.HeldRowView{}, purchasecommand.ErrHeldRowNotFound
}
