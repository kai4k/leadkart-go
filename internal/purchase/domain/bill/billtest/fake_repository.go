// Package billtest provides the in-memory FakeRepository implementing [bill.Repository]: the same
// supplier invoice cannot be entered twice in a fiscal year (the unique key of the table), a missing or
// foreign-tenant bill is ErrNotFound, and events are drained on every persisted change.
// One fake per test: it carries no lock, so it must not be shared across parallel tests.
package billtest

import (
	"cmp"
	"context"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
)

// FakeRepository is the in-memory [bill.Repository].
type FakeRepository struct {
	// Bills is the store by id.
	Bills map[bill.ID]*bill.Bill
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Bills: map[bill.ID]*bill.Bill{}}
}

var _ bill.Repository = (*FakeRepository)(nil)

// Add stores the bill; bill.ErrDuplicate when the supplier's invoice was already entered in the fiscal year.
func (r *FakeRepository) Add(_ context.Context, b *bill.Bill) error {
	for _, o := range r.Bills {
		if o.TenantID() == b.TenantID() && o.SupplierID() == b.SupplierID() && o.InvoiceKey() == b.InvoiceKey() && o.FiscalYear() == b.FiscalYear() {
			return bill.ErrDuplicate
		}
	}
	_ = b.PullEvents()
	r.Bills[b.ID()] = b
	return nil
}

// GetByID returns the bill of the tenant or bill.ErrNotFound.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenancy.ID, id bill.ID) (*bill.Bill, error) {
	b, ok := r.Bills[id]
	if !ok || b.TenantID() != tenantID {
		return nil, bill.ErrNotFound
	}
	return b, nil
}

// ListLiveByReceipts returns the supplier's live bills that bill one of the receipts.
func (r *FakeRepository) ListLiveByReceipts(_ context.Context, tenantID tenancy.ID, supplierID string, grnIDs []string) ([]*bill.Bill, error) {
	var out []*bill.Bill
	for _, b := range r.Bills {
		if b.TenantID() == tenantID && b.SupplierID() == supplierID && b.Status() != bill.StatusCancelled &&
			slices.ContainsFunc(b.Lines(), func(l bill.Line) bool { return slices.Contains(grnIDs, l.GRNID) }) {
			out = append(out, b)
		}
	}
	slices.SortFunc(out, func(x, y *bill.Bill) int {
		return cmp.Or(x.CreatedAt().Compare(y.CreatedAt()), cmp.Compare(x.NumberSeq(), y.NumberSeq()))
	})
	return out, nil
}

// ExistsInvoice reports whether the supplier's invoice was already entered in the fiscal year.
func (r *FakeRepository) ExistsInvoice(_ context.Context, tenantID tenancy.ID, supplierID, invoiceKey, fiscalYear string) (bool, error) {
	for _, o := range r.Bills {
		if o.TenantID() == tenantID && o.SupplierID() == supplierID && o.InvoiceKey() == invoiceKey && o.FiscalYear() == fiscalYear {
			return true, nil
		}
	}
	return false, nil
}

// ListInvoices returns the invoices billed by a live bill of one of the suppliers under one of the keys.
func (r *FakeRepository) ListInvoices(_ context.Context, tenantID tenancy.ID, supplierIDs, invoiceKeys []string) ([]bill.Invoice, error) {
	var out []bill.Invoice
	for _, o := range r.Bills {
		if o.TenantID() == tenantID && o.Status() != bill.StatusCancelled && slices.Contains(supplierIDs, o.SupplierID()) && slices.Contains(invoiceKeys, o.InvoiceKey()) {
			out = append(out, bill.Invoice{SupplierID: o.SupplierID(), Key: o.InvoiceKey(), FiscalYear: o.FiscalYear()})
		}
	}
	return out, nil
}

// UpdateByID runs the mutator on the stored bill and drains its events.
func (r *FakeRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id bill.ID, mutator func(*bill.Bill) (bool, error)) error {
	b, err := r.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	persist, err := mutator(b)
	if err != nil || !persist {
		return err
	}
	_ = b.PullEvents()
	return nil
}
