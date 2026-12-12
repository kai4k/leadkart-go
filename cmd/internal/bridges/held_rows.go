package bridges

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// ErrHeldRowReaderUnbound is what [UnboundHeldRows] answers until the composition root binds the imports
// module's held-row query. It is no "not found": on the released path that would be the stale-row skip, and
// every released row would be dropped silently. It fails closed instead (a 500 on the route, a retry of the
// delivery on the subscriber), writing nothing.
var ErrHeldRowReaderUnbound = errors.New("purchase import: the held-row reader is not bound by the composition root yet")

// UnboundHeldRows is Purchase's held-row port until Task X1 binds it to the imports module's held-row query.
// Same semantics as the Orders unbound readers (ErrImportReaderUnbound): fail closed. Deleted when Orders'
// bridge is merged in (X1 binds the real reader).
type UnboundHeldRows struct{}

var _ purchasecommand.HeldRowReader = UnboundHeldRows{}

// HeldRow answers [ErrHeldRowReaderUnbound].
func (UnboundHeldRows) HeldRow(context.Context, tenant.ID, uuid.UUID) (bulkimport.HeldRowView, error) {
	return bulkimport.HeldRowView{}, ErrHeldRowReaderUnbound
}
