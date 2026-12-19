// Package kind names the documents that can be printed.
package kind

// Slug is a document kind as it appears in a path.
type Slug string

// The kinds of document.
const (
	Invoice           Slug = "invoice"
	CreditNote        Slug = "credit-note"
	Receipt           Slug = "receipt"
	DepositSlip       Slug = "deposit-slip"
	PackingSlip       Slug = "packing-slip"
	CustomerStatement Slug = "customer-statement"
	PurchaseOrder     Slug = "purchase-order"
	DebitNote         Slug = "debit-note"
	JobWorkChallan    Slug = "job-work-challan"
)
