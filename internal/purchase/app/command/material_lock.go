package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MaterialLocker takes a company's packing-material lock: the company's material stock is one aggregate. Every write
// that moves stock (a goods receipt, its cancellation, job work sent or received back, a count correction) takes it,
// first in its transaction, so two writes naming the same materials in different orders cannot deadlock. The
// repository refuses a stock movement written without it ([material.ErrMaterialLockNotHeld]).
//
// It needs the unit of work on ctx and holds the lock to the transaction's end.
type MaterialLocker interface {
	// LockMaterials takes the company's packing-material lock.
	LockMaterials(ctx context.Context, tid tenant.ID) error
}
