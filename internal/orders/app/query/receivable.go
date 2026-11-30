package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ReceivableView is what an order's invoice owes, as the receivables projection works it out:
// outstanding = billed − net received − credited − written off (and, once the receivables work
// merges, + bounce charges). The web shows it; it never re-computes it (Go is the source of truth).
type ReceivableView struct {
	BilledPaise      int64
	ReceivedPaise    int64
	CreditedPaise    int64
	WrittenOffPaise  int64
	OutstandingPaise int64
}

// ErrReceivableNotFound is an invoice the projection holds no row for (yet).
var ErrReceivableNotFound = errors.New("orders query: no receivable for the invoice")

// ReceivableReader reads an invoice's receivable, or [ErrReceivableNotFound].
type ReceivableReader interface {
	ReceivableOf(ctx context.Context, tenantID tenant.ID, invoiceID string) (*ReceivableView, error)
}

// OrderReceivableQuery names the order's invoice.
type OrderReceivableQuery struct {
	TenantID  tenant.ID
	InvoiceID string
}

// OrderReceivableHandler serves the order read's receivable. The caller has already read the order
// under its lead scope.
type OrderReceivableHandler struct{ reader ReceivableReader }

// NewOrderReceivableHandler wires the handler.
func NewOrderReceivableHandler(reader ReceivableReader) OrderReceivableHandler {
	if reader == nil {
		panic("query: NewOrderReceivableHandler reader required")
	}
	return OrderReceivableHandler{reader: reader}
}

// Handle returns the receivable, or nil for an order with no invoice.
func (h OrderReceivableHandler) Handle(ctx context.Context, q OrderReceivableQuery) (*ReceivableView, error) {
	if q.InvoiceID == "" {
		return nil, nil //nolint:nilnil // no invoice: nothing is owed, not an error
	}
	v, err := h.reader.ReceivableOf(ctx, q.TenantID, q.InvoiceID)
	if errors.Is(err, ErrReceivableNotFound) {
		return nil, nil //nolint:nilnil // the projection holds no row yet: nothing to show, not an error
	}
	if err != nil {
		return nil, fmt.Errorf("orders order_receivable: %w", err)
	}
	return v, nil
}
