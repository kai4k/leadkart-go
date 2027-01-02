package bill

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ErrNotFound — no bill for the (tenant, id) pair (404).
var ErrNotFound = errors.New("bill: not found")

// ErrDuplicate — the supplier's invoice was already entered in this fiscal year (409 duplicate_bill).
var ErrDuplicate = errors.New("bill: this supplier invoice was already entered")

// Invoice names a supplier's invoice: its normalised number and its fiscal year.
type Invoice struct{ SupplierID, Key, FiscalYear string }

// Repository persists [Bill] aggregates.
type Repository interface {
	// Add persists a new bill and drains its events. [ErrDuplicate] on the unique invoice key.
	Add(ctx context.Context, b *Bill) error

	// GetByID returns the bill or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*Bill, error)

	// ListLiveByReceipts returns the supplier's bills that are not cancelled and bill a line of one of the
	// receipts, in the order they were entered: a bill entered later never takes over a bill-less debit note.
	ListLiveByReceipts(ctx context.Context, tenantID tenancy.ID, supplierID string, grnIDs []string) ([]*Bill, error)

	// ExistsInvoice reports whether the supplier's invoice (its normalised key) was already entered
	// in the fiscal year: a cheap early answer for the duplicate guard, before any receipt is locked.
	// Add's unique violation stays the final guard.
	ExistsInvoice(ctx context.Context, tenantID tenancy.ID, supplierID, invoiceKey, fiscalYear string) (bool, error)

	// ListInvoices answers which of the suppliers' invoices with one of the keys have a live bill.
	ListInvoices(ctx context.Context, tenantID tenancy.ID, supplierIDs, invoiceKeys []string) ([]Invoice, error)

	// UpdateByID row-locks the bill, runs mutator, persists and drains events when it returns
	// (true, nil); (false, nil) is a no-op; an error rolls back. Joins a surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, mutator func(*Bill) (bool, error)) error
}
