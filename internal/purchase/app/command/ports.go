// Package command holds the Purchase command handlers: the handler IS the orchestrator and the
// contract (TDL). The two steps that touch another module (stock in and out of Inventory, the product
// catalogue, the company's state code) are small ports declared here and bound at the composition
// root, where a step joins the caller's transaction or fails closed without one (ADR 0072).
package command

import (
	"context"
	"errors"
	"time"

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
	// ErrCompanyGSTINMissing — the company has no GSTIN, so its state is unknown and no tax head can be
	// chosen (422 company_gstin_missing, the code Orders answers for the same company, GOR-I2).
	ErrCompanyGSTINMissing = errors.New("purchase: the company has no GSTIN (record it to know its state)")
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

// ItemFacts are the catalogue facts a document line stamps from the master.
type ItemFacts struct {
	Name       string
	HSN        string
	GSTRateBps int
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

// CompanyStateResolver answers the company's own GST state code (the first two digits of its GSTIN).
type CompanyStateResolver interface {
	StateCode(ctx context.Context, tenantID tenant.ID) (string, error)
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
