package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// OrderReceivableView is what an order's invoice owes, as the receivables projection works it out:
// outstanding = billed − net received (refunds and cheque returns negative) − credited − written off
// + bounce charges owed on the order − the customer credit applied to it + its own credit applied to other
// bills. The web shows it; it never re-computes it (Go is the source of truth). The receivables list row is
// [ReceivableView].
type OrderReceivableView struct {
	BilledPaise      int64
	ReceivedPaise    int64
	CreditedPaise    int64
	WrittenOffPaise  int64
	ChargesPaise     int64 // bounce charges owed on top of the bill (GOR-M14)
	AppliedInPaise   int64 // the customer credit applied to the invoice (a token receipt included), net of reversals
	AppliedOutPaise  int64 // the invoice's own credit applied to other bills, net of reversals
	OutstandingPaise int64
}

// ErrOrderReceivableNotFound is an invoice the projection holds no row for (yet).
var ErrOrderReceivableNotFound = errors.New("orders query: no receivable for the invoice")

// OrderReceivableReader reads an invoice's receivable, or [ErrOrderReceivableNotFound].
type OrderReceivableReader interface {
	ReceivableOf(ctx context.Context, tenantID tenant.ID, invoiceID string) (*OrderReceivableView, error)
}

// OrderReceivableQuery names the order's invoice.
type OrderReceivableQuery struct {
	TenantID  tenant.ID
	InvoiceID string
}

// OrderReceivableHandler serves the order read's receivable. The caller has already read the order
// under its lead scope.
type OrderReceivableHandler struct{ reader OrderReceivableReader }

// NewOrderReceivableHandler wires the handler.
func NewOrderReceivableHandler(reader OrderReceivableReader) OrderReceivableHandler {
	if reader == nil {
		panic("query: NewOrderReceivableHandler reader required")
	}
	return OrderReceivableHandler{reader: reader}
}

// Handle returns the receivable, or nil for an order with no invoice.
func (h OrderReceivableHandler) Handle(ctx context.Context, q OrderReceivableQuery) (*OrderReceivableView, error) {
	if q.InvoiceID == "" {
		return nil, nil //nolint:nilnil // no invoice: nothing is owed, not an error
	}
	v, err := h.reader.ReceivableOf(ctx, q.TenantID, q.InvoiceID)
	if errors.Is(err, ErrOrderReceivableNotFound) {
		return nil, nil //nolint:nilnil // the projection holds no row yet: nothing to show, not an error
	}
	if err != nil {
		return nil, fmt.Errorf("orders order_receivable: %w", err)
	}
	return v, nil
}
