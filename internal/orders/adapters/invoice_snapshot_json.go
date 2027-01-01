package adapters

import (
	"encoding/json"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
)

// The shapes of orders.invoices' buyer, seller, payment_details and terms jsonb. The fields mirror the
// domain structs in order, so a conversion between them fails to compile when one gains a field.
type jsonBuyer struct {
	LeadID             string `json:"-"`
	Name               string `json:"name"`
	GSTIN              string `json:"gstin"`
	ContactPerson      string `json:"contact_person"`
	PhoneE164          string `json:"phone_e164"`
	Email              string `json:"email"`
	AddressLine1       string `json:"address_line1"`
	AddressLine2       string `json:"address_line2"`
	City               string `json:"city"`
	District           string `json:"district"`
	Pincode            string `json:"pincode"`
	StateCode          string `json:"state_code"`
	PAN                string `json:"pan"`
	DrugLicenceNumbers string `json:"drug_licence_numbers"`
}

type jsonLicence struct {
	Forms   []string `json:"forms"`
	Number  string   `json:"number"`
	ValidTo string   `json:"valid_to"`
}

type jsonSeller struct {
	LegalName       string        `json:"legal_name"`
	DisplayName     string        `json:"display_name"`
	Street          string        `json:"street"`
	City            string        `json:"city"`
	District        string        `json:"district"`
	Pincode         string        `json:"pincode"`
	StateCode       string        `json:"state_code"`
	GSTIN           string        `json:"gstin"`
	PAN             string        `json:"pan"`
	Phone           string        `json:"phone"`
	Email           string        `json:"email"`
	Website         string        `json:"website"`
	Licences        []jsonLicence `json:"licences"`
	LogoFileID      string        `json:"logo_file_id"`
	SignatureFileID string        `json:"signature_file_id"`
	SignatoryName   string        `json:"signatory_name"`
	SignatoryTitle  string        `json:"signatory_title"`
}

type jsonBank struct {
	Name          string `json:"name"`
	Bank          string `json:"bank"`
	Branch        string `json:"branch"`
	IFSC          string `json:"ifsc"`
	AccountNumber string `json:"account_number"`
}

type jsonPayment struct {
	Bank      *jsonBank `json:"bank"`
	UPIID     string    `json:"upi_id"`
	ShowUPIQR bool      `json:"show_upi_qr"`
}

type jsonTerms struct {
	InvoiceTerms string `json:"invoice_terms"`
	Declaration  string `json:"declaration"`
	Jurisdiction string `json:"jurisdiction"`
}

type invoiceBlocks struct{ buyer, seller, payment, terms []byte }

func jsonSellerOf(s invoice.Seller) jsonSeller {
	out := jsonSeller{
		LegalName: s.LegalName, DisplayName: s.DisplayName, Street: s.Street, City: s.City, District: s.District,
		Pincode: s.Pincode, StateCode: s.StateCode, GSTIN: s.GSTIN, PAN: s.PAN, Phone: s.Phone, Email: s.Email,
		Website: s.Website, Licences: make([]jsonLicence, len(s.Licences)), LogoFileID: s.LogoFileID,
		SignatureFileID: s.SignatureFileID, SignatoryName: s.SignatoryName, SignatoryTitle: s.SignatoryTitle,
	}
	for i, l := range s.Licences {
		out.Licences[i] = jsonLicence(l)
	}
	return out
}

func (s jsonSeller) seller() invoice.Seller {
	var licences []invoice.Licence
	for _, l := range s.Licences {
		licences = append(licences, invoice.Licence(l))
	}
	return invoice.Seller{
		LegalName: s.LegalName, DisplayName: s.DisplayName, Street: s.Street, City: s.City, District: s.District,
		Pincode: s.Pincode, StateCode: s.StateCode, GSTIN: s.GSTIN, PAN: s.PAN, Phone: s.Phone, Email: s.Email,
		Website: s.Website, Licences: licences, LogoFileID: s.LogoFileID, SignatureFileID: s.SignatureFileID,
		SignatoryName: s.SignatoryName, SignatoryTitle: s.SignatoryTitle,
	}
}

// marshalParties is the seller and buyer jsonb a receipt or a credit note keeps, in the invoice's shapes.
func marshalParties(p invoice.Parties) (seller, buyer []byte, err error) {
	if seller, err = json.Marshal(jsonSellerOf(p.Seller)); err != nil {
		return nil, nil, fmt.Errorf("orders repo: marshal seller: %w", err)
	}
	if buyer, err = json.Marshal(jsonBuyer(p.Buyer)); err != nil {
		return nil, nil, fmt.Errorf("orders repo: marshal buyer: %w", err)
	}
	return seller, buyer, nil
}

// marshalPrinted is a deposit slip's seller and account columns; both are NULL for a draft.
func marshalPrinted(p *depositslip.Printed) (seller, account []byte, err error) {
	if p == nil {
		return nil, nil, nil
	}
	if seller, err = json.Marshal(jsonSellerOf(p.Seller)); err != nil {
		return nil, nil, fmt.Errorf("orders repo: marshal seller: %w", err)
	}
	if account, err = json.Marshal(jsonBank(p.Account)); err != nil {
		return nil, nil, fmt.Errorf("orders repo: marshal bank account: %w", err)
	}
	return seller, account, nil
}

func unmarshalPrinted(seller, account []byte) (*depositslip.Printed, error) {
	if seller == nil {
		return nil, nil //nolint:nilnil // a draft has nothing printed
	}
	var (
		s jsonSeller
		b jsonBank
	)
	if err := json.Unmarshal(seller, &s); err != nil {
		return nil, fmt.Errorf("orders repo: unmarshal seller: %w", err)
	}
	if err := json.Unmarshal(account, &b); err != nil {
		return nil, fmt.Errorf("orders repo: unmarshal bank account: %w", err)
	}
	return &depositslip.Printed{Seller: s.seller(), Account: invoice.Bank(b)}, nil
}

// unmarshalParties reads them back; leadID is the row's customer column, which the buyer jsonb leaves out.
func unmarshalParties(seller, buyer []byte, leadID string) (invoice.Parties, error) {
	var (
		s jsonSeller
		b jsonBuyer
	)
	if err := json.Unmarshal(seller, &s); err != nil {
		return invoice.Parties{}, fmt.Errorf("orders repo: unmarshal seller: %w", err)
	}
	if err := json.Unmarshal(buyer, &b); err != nil {
		return invoice.Parties{}, fmt.Errorf("orders repo: unmarshal buyer: %w", err)
	}
	b.LeadID = leadID
	return invoice.Parties{Seller: s.seller(), Buyer: invoice.Buyer(b)}, nil
}

func marshalInvoiceBlocks(inv *invoice.Invoice) (invoiceBlocks, error) {
	p := inv.Payment()
	payment := jsonPayment{Bank: (*jsonBank)(p.Bank), UPIID: p.UPIID, ShowUPIQR: p.ShowUPIQR}
	var out invoiceBlocks
	for _, b := range []struct {
		into *[]byte
		v    any
	}{
		{&out.buyer, jsonBuyer(inv.Buyer())}, {&out.seller, jsonSellerOf(inv.Seller())},
		{&out.payment, payment}, {&out.terms, jsonTerms(inv.Terms())},
	} {
		raw, err := json.Marshal(b.v)
		if err != nil {
			return invoiceBlocks{}, fmt.Errorf("orders repo: marshal invoice block: %w", err)
		}
		*b.into = raw
	}
	return out, nil
}

type invoiceParts struct {
	buyer   invoice.Buyer
	seller  invoice.Seller
	payment invoice.Payment
	terms   invoice.Terms
}

func unmarshalInvoiceBlocks(row db.OrdersInvoice) (invoiceParts, error) {
	var (
		b jsonBuyer
		s jsonSeller
		p jsonPayment
		t jsonTerms
	)
	for _, part := range []struct {
		raw  []byte
		into any
	}{{row.Buyer, &b}, {row.Seller, &s}, {row.PaymentDetails, &p}, {row.Terms, &t}} {
		if err := json.Unmarshal(part.raw, part.into); err != nil {
			return invoiceParts{}, fmt.Errorf("orders repo: unmarshal invoice block: %w", err)
		}
	}
	// The plain columns are the record of who was billed; the jsonb adds the rest.
	b.LeadID, b.Name, b.GSTIN = pgconv.UUIDFromPg(row.CustomerLeadID).String(), row.BuyerName, row.BuyerGstin
	return invoiceParts{
		buyer:   invoice.Buyer(b),
		seller:  s.seller(),
		payment: invoice.Payment{Bank: (*invoice.Bank)(p.Bank), UPIID: p.UPIID, ShowUPIQR: p.ShowUPIQR},
		terms:   invoice.Terms(t),
	}, nil
}
