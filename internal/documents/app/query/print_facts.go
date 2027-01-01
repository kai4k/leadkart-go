package query

import (
	"errors"
	"time"
)

// ErrFactsNotFound means the owning module has no such record.
var ErrFactsNotFound = errors.New("documents: facts not found")

// The shapes another module's records arrive in to be printed. A bridge fills them from the owning
// module's queries, and the print sources lay them out; they carry no rule. Money is in paise.

// CompanyFacts is the issuing company as recorded.
type CompanyFacts struct {
	LegalName   string
	DisplayName string
	Street      string
	City        string
	District    string
	Pincode     string
	StateCode   string
	GSTIN       string
	PAN         string
}

// LicenceFacts is one of the company's drug licences.
type LicenceFacts struct {
	Forms   []string
	Number  string
	ValidTo string
}

// PrintFacts is the company's print settings; the file ids are stored pictures, blank when not set.
type PrintFacts struct {
	LogoFileID      string
	SignatureFileID string
	Phone           string
	Email           string
	Website         string
	SignatoryName   string
	SignatoryTitle  string
}

// SupplierFacts is a supplier or job worker as recorded.
type SupplierFacts struct {
	Name        string
	Address     string
	StateCode   string
	GSTIN       string
	PAN         string
	DrugLicence string
	MfgLicence  string
	Phone       string
	Email       string
}

// PurchaseOrderFacts is one purchase order; Draft orders are not printed.
type PurchaseOrderFacts struct {
	Number     string
	Date       time.Time
	ExpectedOn *time.Time
	Draft      bool
	Cancelled  bool
	Notes      string
	Version    int64
	Seller     SellerFacts
	Supplier   SupplierFacts
	Lines      []PurchaseOrderLineFacts
}

// PurchaseOrderLineFacts is one line of a purchase order.
type PurchaseOrderLineFacts struct {
	Description  string `json:"description"`
	HSN          string `json:"hsn"`
	Quantity     int64  `json:"quantity"`
	FreeQuantity int64  `json:"free_quantity"`
	RatePaise    int64  `json:"rate_paise"`
	GSTRateBps   int32  `json:"gst_rate_bps"`
	TaxablePaise int64  `json:"taxable_paise"`
	TaxPaise     int64  `json:"tax_paise"`
	AmountPaise  int64  `json:"amount_paise"`
}

// DebitNoteFacts is one debit note; Confirmed is false while its stock has not left, or never did.
type DebitNoteFacts struct {
	Number       string
	Date         time.Time
	Confirmed    bool
	Reason       string
	BillNumber   string
	BillDate     *time.Time
	Version      int64
	Seller       SellerFacts
	Supplier     SupplierFacts
	Lines        []DebitNoteLineFacts
	TaxablePaise int64
	CGSTPaise    int64
	SGSTPaise    int64
	IGSTPaise    int64
	AmountPaise  int64
}

// DebitNoteLineFacts is one line of a debit note.
type DebitNoteLineFacts struct {
	Description  string `json:"description"`
	HSN          string `json:"hsn"`
	BatchNumber  string `json:"batch_number"`
	Quantity     int64  `json:"quantity"`
	RatePaise    int64  `json:"rate_paise"`
	GSTRateBps   int32  `json:"gst_rate_bps"`
	TaxablePaise int64  `json:"taxable_paise"`
	CGSTPaise    int64  `json:"cgst_paise"`
	SGSTPaise    int64  `json:"sgst_paise"`
	IGSTPaise    int64  `json:"igst_paise"`
	AmountPaise  int64  `json:"amount_paise"`
}

// JobWorkChallanFacts is one delivery challan for goods sent for job work.
type JobWorkChallanFacts struct {
	Number      string
	Date        time.Time
	ReturnDueOn time.Time
	Purpose     string
	Version     int64
	Seller      SellerFacts
	JobWorker   SupplierFacts
	Lines       []JobWorkLineFacts
	TotalPaise  int64
}

// JobWorkLineFacts is one material sent.
type JobWorkLineFacts struct {
	Description string `json:"description"`
	HSN         string `json:"hsn"`
	UQC         string `json:"uqc"`
	Quantity    int64  `json:"quantity"`
	ValuePaise  int64  `json:"value_paise"`
	GSTRateBps  int32  `json:"gst_rate_bps"`
}

// BankAccountFacts is one of the company's bank accounts with its full number.
type BankAccountFacts struct {
	Name          string `json:"name"`
	Bank          string `json:"bank"`
	Branch        string `json:"branch"`
	IFSC          string `json:"ifsc"`
	AccountNumber string `json:"account_number"`
}

// DepositSlipFacts is one bank deposit slip.
type DepositSlipFacts struct {
	Number string
	Date   time.Time
	// Seller is the company as the deposit recorded it; nil while the slip is a draft.
	Seller     *SellerFacts
	Account    BankAccountFacts
	Cheques    []SlipChequeFacts
	TotalPaise int64
}

// SlipChequeFacts is one cheque on a deposit slip.
type SlipChequeFacts struct {
	Number      string    `json:"number"`
	Date        time.Time `json:"-"`
	DraweeBank  string    `json:"drawee_bank"`
	DrawerName  string    `json:"drawer_name"`
	AmountPaise int64     `json:"amount_paise"`
}
