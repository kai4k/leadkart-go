package invoice

import (
	"fmt"

	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// Buyer is the customer the invoice bills, as CRM recorded them when it was issued.
type Buyer struct {
	LeadID, Name string
	// GSTIN is "" for an unregistered buyer.
	GSTIN                      string
	ContactPerson, PhoneE164   string
	Email                      string
	AddressLine1, AddressLine2 string
	City, District, Pincode    string
	StateCode, PAN             string
	DrugLicenceNumbers         string
}

// Licence is one of the seller's drug licences valid on the day of the invoice.
type Licence struct {
	Forms  []string
	Number string
	// ValidTo is "YYYY-MM-DD", "" for a licence with no end.
	ValidTo string
}

// Seller is the company as it printed itself when the invoice was issued.
type Seller struct {
	LegalName, DisplayName          string
	Street, City, District, Pincode string
	StateCode, GSTIN, PAN           string
	Phone, Email, Website           string
	Licences                        []Licence
	LogoFileID, SignatureFileID     string
	SignatoryName, SignatoryTitle   string
}

// Parties are the two sides of a document as they were recorded when it was issued.
type Parties struct {
	Seller Seller
	Buyer  Buyer
}

// Bank is the account the invoice asks to be paid into.
type Bank struct {
	Name, Bank, Branch, IFSC, AccountNumber string
}

// Payment is how the invoice asks to be paid; Bank is nil when the company prints none.
type Payment struct {
	Bank      *Bank
	UPIID     string
	ShowUPIQR bool
}

// Terms are the printed terms.
type Terms struct {
	InvoiceTerms, Declaration, Jurisdiction string
}

// AssignBatches returns items with the batches each ships, taken in order from the product's
// allocations; a product's batches must add up to its lines' units.
func AssignBatches(items []quotation.LineItem, byProduct map[string][]quotation.LineBatch) ([]quotation.LineItem, error) {
	left := make(map[string][]quotation.LineBatch, len(byProduct))
	for p, bs := range byProduct {
		left[p] = append([]quotation.LineBatch(nil), bs...)
	}
	out := append([]quotation.LineItem(nil), items...)
	for i := range out {
		need := out[i].Units()
		out[i].Batches = nil
		for need > 0 {
			bs := left[out[i].ProductID]
			if len(bs) == 0 {
				return nil, fmt.Errorf("%w: product %s has fewer units allocated than ordered", ErrInvalid, out[i].ProductID)
			}
			take := bs[0]
			take.Quantity = min(take.Quantity, need)
			out[i].Batches = append(out[i].Batches, take)
			need -= take.Quantity
			if bs[0].Quantity -= take.Quantity; bs[0].Quantity == 0 {
				left[out[i].ProductID] = bs[1:]
			}
		}
	}
	for p, bs := range left {
		if len(bs) > 0 {
			return nil, fmt.Errorf("%w: product %s has more units allocated than ordered", ErrInvalid, p)
		}
	}
	return out, nil
}
