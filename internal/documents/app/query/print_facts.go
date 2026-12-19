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
	Supplier   SupplierFacts
	Lines      []PurchaseOrderLineFacts
}

// PurchaseOrderLineFacts is one line of a purchase order.
type PurchaseOrderLineFacts struct {
	Description  string
	HSN          string
	Quantity     int64
	FreeQuantity int64
	RatePaise    int64
	GSTRateBps   int32
	TaxablePaise int64
	TaxPaise     int64
	AmountPaise  int64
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
	Description  string
	HSN          string
	BatchNumber  string
	Quantity     int64
	RatePaise    int64
	GSTRateBps   int32
	TaxablePaise int64
	CGSTPaise    int64
	SGSTPaise    int64
	IGSTPaise    int64
	AmountPaise  int64
}

// JobWorkChallanFacts is one delivery challan for goods sent for job work.
type JobWorkChallanFacts struct {
	Number      string
	Date        time.Time
	ReturnDueOn time.Time
	Purpose     string
	Version     int64
	JobWorker   SupplierFacts
	Lines       []JobWorkLineFacts
	TotalPaise  int64
}

// JobWorkLineFacts is one material sent.
type JobWorkLineFacts struct {
	Description string
	HSN         string
	UQC         string
	Quantity    int64
	ValuePaise  int64
	GSTRateBps  int32
}

// BankAccountFacts is one of the company's bank accounts with its full number.
type BankAccountFacts struct {
	Name          string
	Bank          string
	Branch        string
	IFSC          string
	AccountNumber string
}

// DepositSlipFacts is one bank deposit slip. A slip has no version number; ChangedAt is its last change.
type DepositSlipFacts struct {
	Number     string
	ChangedAt  time.Time
	Date       time.Time
	Account    BankAccountFacts
	Cheques    []SlipChequeFacts
	TotalPaise int64
}

// SlipChequeFacts is one cheque on a deposit slip.
type SlipChequeFacts struct {
	Number      string
	Date        time.Time
	DraweeBank  string
	DrawerName  string
	AmountPaise int64
}
