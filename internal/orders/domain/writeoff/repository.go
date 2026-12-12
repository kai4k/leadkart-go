package writeoff

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Repository persists [WriteOff] vouchers. APPEND-ONLY — no UpdateByID: a write-off is posted once
// and never changed (ADR 0063 §3, as the credit note); a mistaken one is answered by a new document,
// never an edit.
//
// arch-test:append-only table=orders.write_offs — posted once, a mistake is a new document (ADR 0063 §3).
type Repository interface {
	// Add persists a new write-off, refreshes the order's receivable in the same transaction and
	// drains its event to the outbox. It joins the transaction on ctx when there is one.
	Add(ctx context.Context, w *WriteOff) error

	// CountByOrder counts the order's write-offs, through the transaction on ctx (the caller holds
	// the order lock, so the count is final).
	CountByOrder(ctx context.Context, tenantID tenant.ID, orderID string) (int, error)

	// ListByOrder returns one keyset page of the order's write-offs, oldest first: the rows after
	// the cursor (the first page when it is zero), at most limit.
	ListByOrder(ctx context.Context, tenantID tenant.ID, orderID string, after pagination.Cursor, limit int) ([]*WriteOff, error)
}
