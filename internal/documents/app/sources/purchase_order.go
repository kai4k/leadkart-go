package sources

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/amountwords"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
)

// PurchaseOrderReader reads one purchase order ([query.ErrFactsNotFound]).
type PurchaseOrderReader interface {
	PurchaseOrder(ctx context.Context, tenantID tenancy.ID, id string) (query.PurchaseOrderFacts, error)
}

// PurchaseOrderData is what the purchase order page shows.
type PurchaseOrderData struct {
	printdoc.Sheet

	Supplier     printdoc.Party                 `json:"supplier"`
	DeliverTo    printdoc.Party                 `json:"deliver_to"`
	ExpectedOn   string                         `json:"expected_on"`
	Notes        string                         `json:"notes"`
	Lines        []query.PurchaseOrderLineFacts `json:"lines,omitzero"`
	TaxablePaise int64                          `json:"taxable_paise"`
	TaxPaise     int64                          `json:"tax_paise"`
	TotalPaise   int64                          `json:"total_paise"`
}

// PurchaseOrder loads purchase orders.
type PurchaseOrder struct {
	Orders      PurchaseOrderReader
	Letterheads Letterheads
}

// Load reads one order; a draft is not printed.
func (s PurchaseOrder) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Header, error) {
	order, err := load(ctx, q, s.Orders.PurchaseOrder)
	if err != nil {
		return nil, err
	}
	if order.Draft {
		return nil, printdoc.ErrSourceNotReady
	}
	head, err := s.Letterheads.Letterhead(ctx, q.TenantID, order.Date)
	if err != nil {
		return nil, err
	}
	data := &PurchaseOrderData{
		Sheet: printdoc.Sheet{Letterhead: head, Meta: printdoc.Meta{
			Kind: kind.PurchaseOrder, Title: "Purchase order", Number: order.Number,
			Date: order.Date.Format(dateLayout),
		}},
		Supplier: supplierParty("To", order.Supplier),
		DeliverTo: printdoc.Party{
			Title: "Deliver to", Name: head.LegalName, AddressLines: head.AddressLines,
			StateCode: head.StateCode, StateName: head.StateName, GSTIN: head.GSTIN,
		},
		ExpectedOn: dateText(order.ExpectedOn), Notes: order.Notes, Lines: order.Lines,
	}
	for _, line := range order.Lines {
		data.TaxablePaise += line.TaxablePaise
		data.TaxPaise += line.TaxPaise
		data.TotalPaise += line.AmountPaise
	}
	data.Cancelled = order.Cancelled
	if data.AmountInWords, err = amountwords.Rupees(data.TotalPaise); err != nil {
		return nil, fmt.Errorf("amount in words: %w", err)
	}
	return data, nil
}
