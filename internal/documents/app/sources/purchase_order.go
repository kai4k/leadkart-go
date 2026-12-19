package sources

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// PurchaseOrderReader reads one purchase order ([query.ErrFactsNotFound]).
type PurchaseOrderReader interface {
	PurchaseOrder(ctx context.Context, tenantID tenant.ID, id string) (query.PurchaseOrderFacts, error)
}

// PurchaseOrderData is what the purchase order template reads.
type PurchaseOrderData struct {
	printdoc.Sheet

	Supplier     printdoc.Party
	DeliverTo    printdoc.Party
	ExpectedOn   string
	Cancelled    bool
	Notes        string
	Lines        []query.PurchaseOrderLineFacts
	TaxablePaise int64
	TaxPaise     int64
	TotalPaise   int64
}

// PurchaseOrder loads purchase orders.
type PurchaseOrder struct {
	Orders      PurchaseOrderReader
	Letterheads Letterheads
}

// Load reads one order; a draft is not printed.
func (s PurchaseOrder) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Document, error) {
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
			Date: order.Date.Format(dateLayout), SourceVersion: order.Version,
		}},
		Supplier: supplierParty("To", order.Supplier),
		DeliverTo: printdoc.Party{
			Title: "Deliver to", Name: head.LegalName, AddressLines: head.AddressLines,
			StateCode: head.StateCode, StateName: head.StateName, GSTIN: head.GSTIN,
		},
		ExpectedOn: dateText(order.ExpectedOn), Cancelled: order.Cancelled, Notes: order.Notes, Lines: order.Lines,
	}
	for _, line := range order.Lines {
		data.TaxablePaise += line.TaxablePaise
		data.TaxPaise += line.TaxPaise
		data.TotalPaise += line.AmountPaise
	}
	return document{meta: data.Meta, data: data}, nil
}
