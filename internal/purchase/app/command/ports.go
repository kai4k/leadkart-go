// Package command holds the Purchase command handlers: the handler IS the orchestrator and the
// contract (TDL). What Purchase asks of another module (the receipt judge and the quarantine read of Inventory, the
// product catalogue, the company's state code) are small read ports declared here and bound at the composition
// root; stock itself moves by event: a goods receipt and a debit note are sagas, Pending then confirmed or failed
// (design X4E).
package command

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// Refusals of the cross-module steps and of the orchestration. Each maps to a wire code in ports.
var (
	// ErrProductNotFound — the product is not in the company's catalogue (422 product_not_found).
	ErrProductNotFound = errors.New("purchase: product not found")
	// ErrProductInactive — an inactive product takes no new order or receipt (422 product_inactive).
	ErrProductInactive = errors.New("purchase: product is inactive")
	// ErrBatchMismatch — the batch exists with another expiry or MRP (409 batch_mismatch).
	ErrBatchMismatch = errors.New("purchase: the batch exists with another expiry or MRP")
	// ErrBatchInvalid — Inventory refused the batch facts (a manufacture date in the future, a bad spec) (422 invalid_batch).
	ErrBatchInvalid = errors.New("purchase: the batch facts are refused")
	// ErrBatchExpired — the batch is past its printed expiry (409 batch_expired).
	ErrBatchExpired = errors.New("purchase: the batch is past its printed expiry")
	// ErrNotQuarantined — fewer units than asked are in quarantine to send back (409 not_quarantined).
	ErrNotQuarantined = errors.New("purchase: the units are not in quarantine")
	// ErrBatchNotFound — the batch to send back does not exist (404 batch_not_found).
	ErrBatchNotFound = errors.New("purchase: batch not found")
	// ErrSupplierInactive — an inactive supplier takes no new document (422 supplier_inactive).
	ErrSupplierInactive = errors.New("purchase: supplier is inactive")
	// ErrWrongSupplier — the document names another supplier than the one it refers to (422 supplier_mismatch).
	ErrWrongSupplier = errors.New("purchase: the document belongs to another supplier")
	// ErrItemMismatch — a receipt line names another item than the order line it receives (422 item_mismatch).
	ErrItemMismatch = errors.New("purchase: the line names another item than the order line")
	// ErrReceiptNotReceived — a bill names a receipt that is not received: pending (Inventory has not taken the stock in) or
	// failed (409 receipt_not_received).
	ErrReceiptNotReceived = errors.New("purchase: the receipt is not received")
	// ErrBillNotOfSupplier — a debit note names a bill of another supplier (422 supplier_mismatch). A credit
	// application to another supplier's bill is creditapplication.ErrNotSameParty.
	ErrBillNotOfSupplier = errors.New("purchase: the bill belongs to another supplier")
)

// The field purchasing needs (completeness code): a product line's GST rate.
const (
	fieldGSTRate = "gst_rate"
)

// ItemFacts are the catalogue facts a document line stamps from the master.
type ItemFacts struct {
	Name string
	HSN  string
	// GSTRateBps is the item's GST rate; meaningful only when GSTRateSet.
	GSTRateBps int
	// GSTRateSet is false for a product imported without a rate: a line of it is refused, never taxed
	// at 0% (preflight H2).
	GSTRateSet bool
	Active     bool
}

// ProductFinder answers what the Inventory catalogue says of a product. ErrProductNotFound when the
// product is not the company's.
type ProductFinder interface {
	Product(ctx context.Context, tenantID tenancy.ID, productID string) (ItemFacts, error)
}

// JudgedLine is one product line of a goods receipt about to be posted, as Inventory judges it: the batch it names, the
// maker printed on it (resolved for the supplier) and the units that would come in (accepted plus free).
type JudgedLine struct {
	LineNo                     int
	ProductID                  string
	BatchNumber                string
	ManufactureDate            time.Time
	ExpiryDate                 time.Time
	ManufacturerName           string
	ManufacturingLicenceNumber string
	MRPPaise                   int64
	LandedRatePaise            int64
	Quantity                   int64
}

// LineVerdict is the judgement of one line: Code is Inventory's refusal code (empty when accepted, else one of the
// [goodsreceipt.FailureCode] values, the one list of receipt refusals), Field and
// FieldCode the printed field a maker or date refusal names, Warnings the non-fatal conditions.
type LineVerdict struct {
	LineNo    int
	Warnings  []string
	Code      string
	Field     string
	FieldCode string
}

// ReceiptAssessor asks Inventory, before a goods receipt is posted, which of its product lines it would refuse. It is a
// read: it writes nothing, and runs before the receipt's transaction. The saga then refuses only what changed in
// between. The answer is aligned with the lines asked.
type ReceiptAssessor interface {
	JudgeReceipt(ctx context.Context, tenantID tenancy.ID, lines []JudgedLine) ([]LineVerdict, error)
}

// QuarantineReader answers how many units of a batch are in quarantine ([ErrBatchNotFound] when the batch is not
// the company's) and which batches were re-batched into it (their receipts brought its units in). Reads, before the debit note's transaction; Inventory decides again when it sends the units back.
type QuarantineReader interface {
	Quarantined(ctx context.Context, tenantID tenancy.ID, batchID string) (int64, error)
	RebatchedFrom(ctx context.Context, tenantID tenancy.ID, batchID string) ([]string, error)
}

// CompanyStateResolver answers the company's own GST facts (Identity's record).
type CompanyStateResolver interface {
	CompanyGST(ctx context.Context, tenantID tenancy.ID) (company.GST, error)
}

// CashLedger answers how much cash a supplier was already paid on a day (Income Tax s.40A(3) warning).
type CashLedger interface {
	CashPaidOn(ctx context.Context, tenantID tenancy.ID, supplierID string, day time.Time) (int64, error)
}

// Tolerances are the company's receipt and billing tolerances: its commerce policy's purchase group
// (PUR-M4; defaults no over-receipt, 2% rate variance, invoice total within ₹1).
type Tolerances struct {
	// OverReceiptBps is the excess over the ordered quantity a receipt may take in (0 = none).
	OverReceiptBps int
	// RateToleranceBps is the variance of a billed rate against its reference rate a bill accepts
	// without review.
	RateToleranceBps int
	// InvoiceTotalTolerancePaise is how far a supplier's invoice total may be from the lines and their tax.
	InvoiceTotalTolerancePaise int64
}

// TolerancesReader reads the company's purchase tolerances from its commerce policy, through the
// transaction on ctx when there is one: Purchase's own event-fed replica of the policy
// (purchase.policy_replica, ADR 0070 D6 and its 2026-12-03 addendum G4); no module reads another's.
type TolerancesReader interface {
	PurchaseTolerances(ctx context.Context, tenantID tenancy.ID) (Tolerances, error)
}

// companyStateOf reads the company and answers its GST state ([company.GST.State]).
func companyStateOf(ctx context.Context, r CompanyStateResolver, tenantID tenancy.ID) (string, error) {
	c, err := r.CompanyGST(ctx, tenantID)
	if err != nil {
		return "", err
	}
	return c.State()
}

// HeldRowReader reads one held row of the Import inbox: its import, kind, key, payload (the row as
// sent), version and whether it is still open. Bound at the composition root to the imports module's
// held-row query (a read in its own transaction); [bulkimport.ErrHeldRowNotFound] ONLY for a row the inbox does not
// hold (an unbound or failing reader answers another error: a route answers 500, a release is redelivered).
type HeldRowReader interface {
	HeldRow(ctx context.Context, tenantID tenancy.ID, rowID uuid.UUID) (bulkimport.HeldRowView, error)
}

// SellerReader answers the company as it prints itself, with the drug licences valid on day. It reads on a
// connection of its own: call it before the transaction opens.
type SellerReader interface {
	Seller(ctx context.Context, tenantID tenancy.ID, day time.Time) (company.Seller, error)
}

// supplierParty is the supplier as a document records it.
func supplierParty(d supplier.Details) company.Supplier {
	return company.Supplier{Name: d.Name, Address: d.Address, StateCode: d.StateCode, GSTIN: d.GSTIN, PAN: d.PAN,
		DrugLicence: d.DrugLicence, MfgLicence: d.MfgLicence, Phone: d.Phone, Email: d.Email}
}
