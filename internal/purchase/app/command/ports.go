// Package command holds the Purchase command handlers: the handler IS the orchestrator and the
// contract (TDL). The two steps that touch another module (stock in and out of Inventory, the product
// catalogue, the company's state code) are small ports declared here and bound at the composition
// root, where a step joins the caller's transaction or fails closed without one (ADR 0072).
package command

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Refusals of the cross-module steps and of the orchestration. Each maps to a wire code in ports.
var (
	// ErrProductNotFound — the product is not in the company's catalogue (422 product_not_found).
	ErrProductNotFound = errors.New("purchase: product not found")
	// ErrProductInactive — an inactive product takes no new order or receipt (422 product_inactive).
	ErrProductInactive = errors.New("purchase: product is inactive")
	// ErrBatchMismatch — the batch exists with another expiry or MRP (409 batch_mismatch).
	ErrBatchMismatch = errors.New("purchase: the batch exists with another expiry or MRP")
	// ErrBatchConflict — another receipt created the same new batch at the same moment; post again (409 batch_conflict).
	ErrBatchConflict = errors.New("purchase: another receipt created this batch at the same moment")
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
	// ErrBillNotOfSupplier — a payment or debit note names a bill of another supplier (422 supplier_mismatch).
	ErrBillNotOfSupplier = errors.New("purchase: the bill belongs to another supplier")
)

// MakerError — Inventory refused the printed maker of a NEW batch; Field is the receipt line member
// (manufacturer_name or manufacturing_licence_number), Code Inventory's wire code (required, too_long,
// invalid_characters). The receipt answers it as a [*LineError] on the line.
type MakerError struct{ Field, Code string }

func (e *MakerError) Error() string { return "purchase: the new batch's " + e.Field + ": " + e.Code }

// The fields purchasing needs (completeness codes): a product line's GST rate, the company's GSTIN.
const (
	fieldGSTRate = "gst_rate"
	fieldGSTIN   = "gstin"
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
	Product(ctx context.Context, tenantID tenant.ID, productID string) (ItemFacts, error)
}

// ReceiveStockRequest is the stock of one goods-receipt line going into Inventory.
type ReceiveStockRequest struct {
	TenantID                   tenant.ID
	Actor                      membership.ID
	ProductID                  string
	BatchNumber                string
	ManufactureDate            time.Time
	ExpiryDate                 time.Time
	ManufacturerName           string
	ManufacturingLicenceNumber string
	MRPPaise                   int64
	LandedRatePaise            int64
	Quantity                   int64
	// Reference is the receipt number (GRN-0001) the ledger row keeps.
	Reference string
}

// ReceiveStockResult names the batch the stock went into.
type ReceiveStockResult struct {
	BatchID string
	// Warnings are non-fatal conditions Inventory reports (past the sellable cut-off).
	Warnings []string
}

// StockReceiver takes stock into Inventory as ONE STEP of the receipt's transaction: it joins the
// transaction in ctx and fails closed without one.
type StockReceiver interface {
	ReceiveStock(ctx context.Context, r ReceiveStockRequest) (ReceiveStockResult, error)
}

// ReturnStockRequest sends quarantined units of a batch back to the manufacturer.
type ReturnStockRequest struct {
	TenantID tenant.ID
	Actor    membership.ID
	BatchID  string
	Quantity int64
	// Reference is the debit note number (DN-0001) the ledger row keeps.
	Reference string
}

// StockReturner sends stock back as ONE STEP of the debit note's transaction (same rule as StockReceiver).
type StockReturner interface {
	ReturnStock(ctx context.Context, r ReturnStockRequest) error
}

// CompanyGST is the company as a purchase document's tax needs it, as Identity records it now.
type CompanyGST struct {
	ID, Name string
	// StateCode is the GST state code of its GSTIN (the first two digits); "" when it has no GSTIN.
	StateCode string
}

// State is the company's GST state code, the tax heads of a purchase document are chosen by. A
// company without a GSTIN answers the [*completeness.MissingError] of purchasing (preflight M5): its
// state is unknown and it may not take input tax.
func (c CompanyGST) State() (string, error) {
	if c.StateCode == "" {
		return "", &completeness.MissingError{
			Kind: completeness.KindCompany, RecordID: c.ID, RecordName: c.Name, Field: fieldGSTIN, Action: completeness.ActionPurchasing,
		}
	}
	return c.StateCode, nil
}

// CompanyStateResolver answers the company's own GST facts (Identity's record).
type CompanyStateResolver interface {
	CompanyGST(ctx context.Context, tenantID tenant.ID) (CompanyGST, error)
}

// CashLedger answers how much cash a supplier was already paid on a day (Income Tax s.40A(3) warning).
type CashLedger interface {
	CashPaidOn(ctx context.Context, tenantID tenant.ID, supplierID string, day time.Time) (int64, error)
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
	PurchaseTolerances(ctx context.Context, tenantID tenant.ID) (Tolerances, error)
}

// companyStateOf reads the company and answers its GST state ([CompanyGST.State]).
func companyStateOf(ctx context.Context, r CompanyStateResolver, tenantID tenant.ID) (string, error) {
	c, err := r.CompanyGST(ctx, tenantID)
	if err != nil {
		return "", err
	}
	return c.State()
}

// Refusals of a retry from the Import inbox (design 2026-12-12 §4.2.3), each a wire code in ports. The
// [HeldRowReader] answers [ErrHeldRowNotFound]; a kind's retry handler answers the rest.
var (
	// ErrHeldRowNotFound — no such held row, or one of another kind or company (404 inbox_row_not_found).
	ErrHeldRowNotFound = errors.New("purchase: held row not found")
	// ErrHeldRowClosed — the row is resolved or dismissed (409 inbox_row_closed).
	ErrHeldRowClosed = errors.New("purchase: the held row is closed")
	// ErrHeldRowMoved — the row is no longer at the version the caller read: an edit won (409 version_conflict).
	ErrHeldRowMoved = errors.New("purchase: the held row changed since it was read")
	// ErrHeldPayloadInvalid — the row's payload is no row of the kind (422 inbox_payload_invalid).
	ErrHeldPayloadInvalid = errors.New("purchase: the held row's payload is not a row of this kind")
)

// HeldRowReader reads one held row of the Import inbox: its import, kind, key, payload (the row as
// sent), version and whether it is still open. Bound at the composition root to the imports module's
// held-row query (a read in its own transaction); [ErrHeldRowNotFound] when there is no such row.
type HeldRowReader interface {
	HeldRow(ctx context.Context, tenantID tenant.ID, rowID uuid.UUID) (bulkimport.HeldRowView, error)
}
