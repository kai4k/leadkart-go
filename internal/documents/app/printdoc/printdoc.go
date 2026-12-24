// Package printdoc holds the shapes a printed document is rendered from. Money is in paise; dates are
// "2006-01-02" and months "2006-01", formatted by the template.
package printdoc

import "github.com/leadkart/leadkart-go/internal/documents/domain/kind"

// The file names a template refers to its pictures by: only files sent with the page are readable.
const (
	LogoFile      = "logo.png"
	SignatureFile = "signature.png"
	UPIQRFile     = "upi-qr.png"
)

// Image is one PNG picture.
type Image struct{ PNG []byte }

// Licence is one drug licence as printed.
type Licence struct {
	Forms   []string
	Number  string
	ValidTo string
}

// Letterhead is the issuing company as printed.
type Letterhead struct {
	LegalName      string
	DisplayName    string
	AddressLines   []string
	StateCode      string
	StateName      string
	GSTIN          string
	PAN            string
	Phone          string
	Email          string
	Website        string
	Licences       []Licence
	Logo           *Image
	Signature      *Image
	SignatoryName  string
	SignatoryTitle string
}

// Party is the other side of a document.
type Party struct {
	Title         string
	Name          string
	ContactPerson string
	AddressLines  []string
	StateCode     string
	StateName     string
	GSTIN         string
	PAN           string
	DrugLicences  string
	Phone         string
	Email         string
}

// Batch is one batch a line was served from.
type Batch struct {
	Number         string
	ExpiryMonth    string
	ManufacturedOn string
	MRPPaise       int64
	Quantity       int64
}

// Line is one item row; Unit is the unit quantity code printed with the quantity (Rule 46).
type Line struct {
	No           int
	Description  string
	HSN          string
	Unit         string
	Batches      []Batch
	Quantity     int64
	UnitMRPPaise int64
	RatePaise    int64
	DiscountBps  int32
	GSTRateBps   int32
	TaxablePaise int64
	CGSTPaise    int64
	SGSTPaise    int64
	IGSTPaise    int64
	AmountPaise  int64
	// FreeQuantity are a scheme's free units. SchemeDiscountPaise is set when they are shown as a
	// discount: Quantity then includes them. Omitted when zero, so earlier documents keep their version.
	FreeQuantity        int64 `json:"free_quantity,omitzero"`
	SchemeDiscountPaise int64 `json:"scheme_discount_paise,omitzero"`
}

// TaxRow is the tax of one HSN at one rate.
type TaxRow struct {
	HSN          string
	RateBps      int32
	TaxablePaise int64
	CGSTPaise    int64
	SGSTPaise    int64
	IGSTPaise    int64
	TaxPaise     int64
}

// Totals closes a document.
type Totals struct {
	SubtotalPaise   int64
	CGSTPaise       int64
	SGSTPaise       int64
	IGSTPaise       int64
	RoundOffPaise   int64
	GrandTotalPaise int64
}

// Payment is how the document is paid.
type Payment struct {
	BankLines []string
	UPIID     string
	UPIQR     []byte
}

// Terms is the small print.
type Terms struct {
	Lines        []string
	Declaration  string
	Jurisdiction string
}

// Meta identifies what is rendered; SourceVersion and ParamsKey tell one rendition from another.
type Meta struct {
	Kind          kind.Slug
	Number        string
	Title         string
	Date          string
	SourceVersion int64
	ParamsKey     string
	CopyLabels    []string
}

// Sheet is what every document has; each document's data embeds it, so that the running header and
// the pictures are the same on all of them.
type Sheet struct {
	Meta       Meta
	Letterhead Letterhead
	Payment    *Payment
}

// Pictures answers the files a page of this sheet refers to.
func (s Sheet) Pictures() map[string][]byte {
	pictures := map[string][]byte{}
	if logo := s.Letterhead.Logo; logo != nil {
		pictures[LogoFile] = logo.PNG
	}
	if signature := s.Letterhead.Signature; signature != nil {
		pictures[SignatureFile] = signature.PNG
	}
	if s.Payment != nil && len(s.Payment.UPIQR) > 0 {
		pictures[UPIQRFile] = s.Payment.UPIQR
	}
	return pictures
}

// SetLetterhead puts the issuing company on the sheet.
func (s *Sheet) SetLetterhead(l Letterhead) { s.Letterhead = l }
