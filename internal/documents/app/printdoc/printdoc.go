// Package printdoc holds what a printed document shows. Money is in paise; dates are
// "2006-01-02" and months "2006-01", formatted by the page.
package printdoc

import "github.com/leadkart/leadkart-go/internal/documents/domain/kind"

// Image is one PNG picture.
type Image struct {
	PNG []byte `json:"png"`
}

// Licence is one drug licence as printed.
type Licence struct {
	Forms   []string `json:"forms,omitzero"`
	Number  string   `json:"number"`
	ValidTo string   `json:"valid_to"`
}

// Letterhead is the issuing company as printed.
type Letterhead struct {
	LegalName      string    `json:"legal_name"`
	DisplayName    string    `json:"display_name"`
	AddressLines   []string  `json:"address_lines,omitzero"`
	StateCode      string    `json:"state_code"`
	StateName      string    `json:"state_name"`
	GSTIN          string    `json:"gstin"`
	PAN            string    `json:"pan"`
	Phone          string    `json:"phone"`
	Email          string    `json:"email"`
	Website        string    `json:"website"`
	Licences       []Licence `json:"licences,omitzero"`
	Logo           *Image    `json:"logo,omitzero"`
	Signature      *Image    `json:"signature,omitzero"`
	SignatoryName  string    `json:"signatory_name"`
	SignatoryTitle string    `json:"signatory_title"`
}

// Party is the other side of a document.
type Party struct {
	Title         string   `json:"title"`
	Name          string   `json:"name"`
	ContactPerson string   `json:"contact_person"`
	AddressLines  []string `json:"address_lines,omitzero"`
	StateCode     string   `json:"state_code"`
	StateName     string   `json:"state_name"`
	GSTIN         string   `json:"gstin"`
	PAN           string   `json:"pan"`
	DrugLicences  string   `json:"drug_licences"`
	Phone         string   `json:"phone"`
	Email         string   `json:"email"`
}

// Batch is one batch a line was served from.
type Batch struct {
	Number         string `json:"number"`
	Manufacturer   string `json:"manufacturer"`
	ExpiryMonth    string `json:"expiry_month"`
	ManufacturedOn string `json:"manufactured_on"`
	MRPPaise       int64  `json:"mrp_paise"`
	Quantity       int64  `json:"quantity"`
}

// Line is one item row; Unit is the unit quantity code printed with the quantity (Rule 46).
type Line struct {
	No           int     `json:"no"`
	Description  string  `json:"description"`
	HSN          string  `json:"hsn"`
	Unit         string  `json:"unit"`
	Batches      []Batch `json:"batches,omitzero"`
	Quantity     int64   `json:"quantity"`
	UnitMRPPaise int64   `json:"unit_mrp_paise"`
	RatePaise    int64   `json:"rate_paise"`
	DiscountBps  int32   `json:"discount_bps"`
	GSTRateBps   int32   `json:"gst_rate_bps"`
	TaxablePaise int64   `json:"taxable_paise"`
	CGSTPaise    int64   `json:"cgst_paise"`
	SGSTPaise    int64   `json:"sgst_paise"`
	IGSTPaise    int64   `json:"igst_paise"`
	AmountPaise  int64   `json:"amount_paise"`
	// FreeQuantity are a scheme's free units. SchemeDiscountPaise is set when they are shown as a
	// discount: Quantity then includes them. Omitted when zero, so earlier documents keep their version.
	FreeQuantity        int64 `json:"free_quantity,omitzero"`
	SchemeDiscountPaise int64 `json:"scheme_discount_paise,omitzero"`
}

// TaxRow is the tax of one HSN at one rate.
type TaxRow struct {
	HSN          string `json:"hsn"`
	RateBps      int32  `json:"rate_bps"`
	TaxablePaise int64  `json:"taxable_paise"`
	CGSTPaise    int64  `json:"cgst_paise"`
	SGSTPaise    int64  `json:"sgst_paise"`
	IGSTPaise    int64  `json:"igst_paise"`
	TaxPaise     int64  `json:"tax_paise"`
}

// Totals closes a document.
type Totals struct {
	SubtotalPaise   int64 `json:"subtotal_paise"`
	CGSTPaise       int64 `json:"cgst_paise"`
	SGSTPaise       int64 `json:"sgst_paise"`
	IGSTPaise       int64 `json:"igst_paise"`
	RoundOffPaise   int64 `json:"round_off_paise"`
	GrandTotalPaise int64 `json:"grand_total_paise"`
}

// Payment is how the document is paid.
type Payment struct {
	BankLines []string `json:"bank_lines,omitzero"`
	UPIID     string   `json:"upi_id"`
	UPIQR     []byte   `json:"upi_qr,omitzero"`
}

// Terms is the small print.
type Terms struct {
	Lines        []string `json:"lines,omitzero"`
	Declaration  string   `json:"declaration"`
	Jurisdiction string   `json:"jurisdiction"`
}

// Meta identifies the document.
type Meta struct {
	Kind       kind.Slug `json:"kind"`
	Number     string    `json:"number"`
	Title      string    `json:"title"`
	Date       string    `json:"date"`
	CopyLabels []string  `json:"copy_labels,omitzero"`
}

// Sheet is what every document has; each document's data embeds it.
type Sheet struct {
	// LayoutVersion tells the page which layout the data was made for.
	LayoutVersion int        `json:"layout_version"`
	Meta          Meta       `json:"meta"`
	Letterhead    Letterhead `json:"letterhead"`
	Payment       *Payment   `json:"payment,omitzero"`
	// AmountInWords is the document's total in words; empty for a document without one.
	AmountInWords string `json:"amount_in_words,omitzero"`
	Cancelled     bool   `json:"cancelled"`
}

// Head answers what every document has.
func (s *Sheet) Head() *Sheet { return s }
