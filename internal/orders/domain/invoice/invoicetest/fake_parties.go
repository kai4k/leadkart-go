package invoicetest

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// Parties is a fake of what an invoice freezes: a licensed, registered company and a named customer.
// Unlicensed drops the licence.
type Parties struct{ Unlicensed bool }

// SellerBlock answers the company.
func (p Parties) SellerBlock(context.Context, tenancy.ID, time.Time) (invoice.Seller, error) {
	s := invoice.Seller{LegalName: "Seller Pharma", GSTIN: "29ABCDE1234F1Z5", Licences: []invoice.Licence{{Forms: []string{"20B"}, Number: "DL-1"}}}
	if p.Unlicensed {
		s.Licences = nil
	}
	return s, nil
}

// BuyerBlock answers the customer.
func (Parties) BuyerBlock(_ context.Context, _ tenancy.ID, leadID string) (invoice.Buyer, error) {
	return invoice.Buyer{LeadID: leadID, Name: "City Medicos"}, nil
}

// PrintTerms answers no bank account and no terms.
func (Parties) PrintTerms(context.Context, tenancy.ID) (invoice.Payment, invoice.Terms, error) {
	return invoice.Payment{}, invoice.Terms{}, nil
}

// Batches is a fake batch reader: one batch per product holding what the order asks of it. None answers
// no allocations.
type Batches struct {
	Orders order.Repository
	None   bool
}

// CurrentBatches answers the order's batches.
func (b Batches) CurrentBatches(ctx context.Context, tid tenancy.ID, id order.ID, _ string) (map[string][]quotation.LineBatch, error) {
	out := map[string][]quotation.LineBatch{}
	if b.None {
		return out, nil
	}
	o, err := b.Orders.GetByID(ctx, tid, id)
	if err != nil {
		return nil, err
	}
	for _, li := range o.ConfirmedItems() {
		if out[li.ProductID] == nil {
			out[li.ProductID] = []quotation.LineBatch{{BatchID: "batch-" + li.ProductID, BatchNumber: "B1", ExpiryMonth: "2030-01"}}
		}
		out[li.ProductID][0].Quantity += int64(li.Quantity)
	}
	return out, nil
}
