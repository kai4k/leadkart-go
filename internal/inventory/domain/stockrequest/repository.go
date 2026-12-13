package stockrequest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrAlreadyDecided is returned by [Repository.Add] when the request id is already in the ledger: two
// deliveries of one request decided it at the same moment. The loser retries, finds the row and answers
// again from it.
var ErrAlreadyDecided = errs.New(errs.KindAlreadyExists, "stock_request", "stock request already decided")

// Repository is the decision ledger. A request is added once and never changed or deleted.
//
// arch-test:append-only table=inventory.stock_requests — a request is decided once (design X4E §1, ADR 0081).
type Repository interface {
	// Add records a decided request, joining the transaction on ctx. [ErrAlreadyDecided] when the id is taken.
	Add(ctx context.Context, r *Request) error
	// GetByID returns a decided request of the tenant, or [ErrNotFound]. Joins the transaction on ctx.
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Request, error)
}
