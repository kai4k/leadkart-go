package query

import (
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// SellerFacts is the company as a sales document snapshotted it at issue.
type SellerFacts struct {
	Company  CompanyFacts
	Licences []LicenceFacts
	Print    PrintFacts
}

// InvoiceFacts is one issued tax invoice.
type InvoiceFacts struct {
	Number        string
	Date          time.Time
	DueOn         *time.Time
	TermsDays     int
	Seller        SellerFacts
	Buyer         PartyFacts
	PlaceOfSupply string
	Lines         []LineFacts
	TaxRows       []TaxRowFacts
	Totals        TotalsFacts
	BankLines     []string
	UPIID         string
	ShowUPIQR     bool
	Terms         TermsFacts
	// OutstandingPaise is what is still due on the invoice today.
	OutstandingPaise int64
	Cancelled        bool
}

// CreditLineFacts is one credited invoice line, by head.
type CreditLineFacts struct {
	No           int    `json:"no"`
	Description  string `json:"description"`
	HSN          string `json:"hsn"`
	GSTRateBps   int32  `json:"gst_rate_bps"`
	TaxablePaise int64  `json:"taxable_paise"`
	CGSTPaise    int64  `json:"cgst_paise"`
	SGSTPaise    int64  `json:"sgst_paise"`
	IGSTPaise    int64  `json:"igst_paise"`
}

// CreditNoteFacts is one credit or cancellation note, with the parties of the invoice it is against.
type CreditNoteFacts struct {
	Title         string
	Number        string
	Date          time.Time
	Reason        string
	InvoiceNumber string
	InvoiceDate   time.Time
	Seller        SellerFacts
	Buyer         PartyFacts
	Lines         []CreditLineFacts
	Totals        TotalsFacts
}

// ApplicationFacts is money of a receipt set against one document.
type ApplicationFacts struct {
	Number      string `json:"number"`
	AmountPaise int64  `json:"amount_paise"`
}

// ReceiptFacts is one receipt of money.
type ReceiptFacts struct {
	Number         string
	Date           time.Time
	AmountPaise    int64
	Method         string
	Reference      string
	Cancelled      bool
	Seller         SellerFacts
	Customer       PartyFacts
	Applications   []ApplicationFacts
	OnAccountPaise int64
	OrderNumber    string
}

// PackingSlipFacts is one consignment note with the invoice of its order.
type PackingSlipFacts struct {
	OrderNumber   string
	InvoiceNumber string
	Seller        SellerFacts
	Buyer         PartyFacts
	Lines         []LineFacts
	Boxes         int32
	WeightGrams   int64
	Carrier       string
	Docket        string
	DispatchedOn  *time.Time
	Date          time.Time
}

// SalesQuery asks for one sales record as far as the caller's lead scope reaches.
type SalesQuery struct {
	TenantID tenancy.ID
	SourceID string
	Scope    leadscope.Scope
}

// ErrFactsNotReady means the record is not yet in a state that is printed.
var ErrFactsNotReady = errors.New("documents: facts not ready")

// PartyFacts is one side of a document.
type PartyFacts struct {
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

// LineFacts is one goods line.
type LineFacts struct {
	No           int
	Description  string
	HSN          string
	Unit         string
	Batches      []BatchFacts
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

// BatchFacts is one batch of a line.
type BatchFacts struct {
	Number         string
	Manufacturer   string
	ExpiryMonth    string
	ManufacturedOn string
	MRPPaise       int64
	Quantity       int64
}

// TaxRowFacts is one row of the HSN summary.
type TaxRowFacts struct {
	HSN          string
	RateBps      int32
	TaxablePaise int64
	CGSTPaise    int64
	SGSTPaise    int64
	IGSTPaise    int64
	TaxPaise     int64
}

// TotalsFacts is the money at the foot.
type TotalsFacts struct {
	SubtotalPaise   int64
	CGSTPaise       int64
	SGSTPaise       int64
	IGSTPaise       int64
	RoundOffPaise   int64
	GrandTotalPaise int64
}

// TermsFacts is the small print.
type TermsFacts struct {
	Lines        []string
	Declaration  string
	Jurisdiction string
}

// StatementEntryFacts is one line of a statement of account; a positive balance is owed by the customer.
type StatementEntryFacts struct {
	Date         time.Time `json:"-"`
	Number       string    `json:"number"`
	Narration    string    `json:"narration"`
	DebitPaise   int64     `json:"debit_paise"`
	CreditPaise  int64     `json:"credit_paise"`
	AppliedPaise int64     `json:"applied_paise"`
	BalancePaise int64     `json:"balance_paise"`
}

// StatementBillFacts is one unpaid bill.
type StatementBillFacts struct {
	Number           string    `json:"number"`
	Date             time.Time `json:"-"`
	DueOn            time.Time `json:"-"`
	AmountPaise      int64     `json:"amount_paise"`
	OutstandingPaise int64     `json:"outstanding_paise"`
	DaysOverdue      int       `json:"days_overdue"`
}

// StatementFacts is what one customer owes and why over [From, To].
type StatementFacts struct {
	From, To                                                      time.Time
	Customer                                                      PartyFacts
	OpeningPaise, TotalDebitPaise, TotalCreditPaise, ClosingPaise int64
	Entries                                                       []StatementEntryFacts
	OpenBills                                                     []StatementBillFacts
}
