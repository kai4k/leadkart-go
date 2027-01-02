// Package ports holds the Purchase module's inbound HTTP adapters per ADR 0002 and the TDL hexagonal
// terminology. Handlers translate request and response shapes into [app.Application] command and query
// calls. Per ADR 0046 the wire shapes here are mirrored in api/openapi.yaml: adding a route or a field
// needs a paired spec update (CI-gated by the route-spec-drift test). Money is int64 paise, dates are
// ISO YYYY-MM-DD, instants are RFC 3339.
package ports

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
)

// ----- shared ------------------------------------------------------------------

// LinkedDocDto is a document another document is tied to.
type LinkedDocDto struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Number string `json:"number"`
	Label  string `json:"label,omitzero"`
	Status string `json:"status,omitzero"`
}

// CreatedResponse is the answer of a create to a caller who may not read what they created (ADR 0074).
type CreatedResponse struct {
	ID     string `json:"id"`
	Number string `json:"number,omitzero"`
	// Warnings are non-fatal conditions: past_sellable_cutoff (a received batch is already past the
	// company cut-off) and cash_over_limit (cash above 10,000 rupees to one supplier in a day).
	Warnings []string `json:"warnings,omitzero"`
	// Status is the saga state of a goods receipt or a debit note that waits for Inventory (pending) or is already
	// settled (received, issued); empty for every other document.
	Status string `json:"status,omitzero"`
}

// ListResponse is the keyset envelope of every list (ADR 0038).
type ListResponse[T any] struct { // arch-test:bare-any-generic — a JSON envelope; T is only marshalled.
	Items      []T    `json:"items"`
	HasMore    bool   `json:"has_more"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// ----- suppliers ---------------------------------------------------------------

// SupplierDto is the wire shape of a supplier.
type SupplierDto struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Kind             string `json:"kind"`
	GSTIN            string `json:"gstin,omitzero"`
	PAN              string `json:"pan,omitzero"`
	StateCode        string `json:"state_code"`
	Address          string `json:"address"`
	Phone            string `json:"phone"`
	Email            string `json:"email"`
	PaymentTermsDays int    `json:"payment_terms_days"`
	MSMEUdyam        string `json:"msme_udyam"`
	MSMECategory     string `json:"msme_category"`
	DrugLicence      string `json:"drug_licence"`
	MfgLicence       string `json:"mfg_licence"`
	IsActive         bool   `json:"is_active"`
	// MissingFields is the supplier's gaps, each with the actions it blocks (a manufacturer a workbook
	// import brought without its licences: drug_licence, mfg_licence; they block nothing); always an
	// array. Incomplete is len > 0.
	MissingFields []completeness.Gap `json:"missing_fields"`
	Incomplete    bool               `json:"incomplete"`
	// OutstandingPaise and OnAccountPaise are present only for a caller who reads bills or payments.
	OutstandingPaise *int64    `json:"outstanding_paise,omitzero"`
	OnAccountPaise   *int64    `json:"on_account_paise,omitzero"`
	Version          int64     `json:"version"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// SupplierRowDto is one line of the supplier list.
type SupplierRowDto struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	Kind             string    `json:"kind"`
	GSTIN            string    `json:"gstin,omitzero"`
	StateCode        string    `json:"state_code"`
	Phone            string    `json:"phone"`
	PaymentTermsDays int       `json:"payment_terms_days"`
	MSMECategory     string    `json:"msme_category"`
	IsActive         bool      `json:"is_active"`
	CreatedAt        time.Time `json:"created_at"`
	// MissingFields and Incomplete: as [SupplierDto].
	MissingFields []completeness.Gap `json:"missing_fields"`
	Incomplete    bool               `json:"incomplete"`
}

// SupplierOptionDto is one entry of the supplier picker.
type SupplierOptionDto struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	StateCode string `json:"state_code"`
	IsActive  bool   `json:"is_active"`
}

// SupplierOptionsResponse is the answer of GET /suppliers/options.
type SupplierOptionsResponse struct {
	Items []SupplierOptionDto `json:"items"`
	// Truncated: more match than are listed; `q` narrows them.
	Truncated bool `json:"truncated"`
}

// SupplierRequest is the body of POST /suppliers; PATCH takes the same fields, all optional.
type SupplierRequest struct {
	Name             *string `json:"name"`
	Kind             *string `json:"kind"`
	GSTIN            *string `json:"gstin"`
	PAN              *string `json:"pan"`
	StateCode        *string `json:"state_code"`
	Address          *string `json:"address"`
	Phone            *string `json:"phone"`
	Email            *string `json:"email"`
	PaymentTermsDays *int    `json:"payment_terms_days"`
	MSMEUdyam        *string `json:"msme_udyam"`
	MSMECategory     *string `json:"msme_category"`
	DrugLicence      *string `json:"drug_licence"`
	MfgLicence       *string `json:"mfg_licence"`
}

// LedgerRowDto is one entry of a supplier's statement.
type LedgerRowDto struct {
	Kind        string    `json:"kind"`
	DocumentID  string    `json:"document_id"`
	Number      string    `json:"number"`
	Date        string    `json:"date"`
	DebitPaise  int64     `json:"debit_paise"`
	CreditPaise int64     `json:"credit_paise"`
	CreatedAt   time.Time `json:"created_at"`
}

// ----- packing material -----------------------------------------------------------

// MaterialDto is the wire shape of a packing material.
type MaterialDto struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Unit           string    `json:"unit"`
	HSN            string    `json:"hsn"`
	GSTRateBps     int       `json:"gst_rate_bps"`
	ReorderLevel   int64     `json:"reorder_level"`
	QuantityOnHand int64     `json:"quantity_on_hand"`
	IsActive       bool      `json:"is_active"`
	Version        int64     `json:"version"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// MaterialRowDto is one line of the packing-material list.
type MaterialRowDto struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Unit           string    `json:"unit"`
	HSN            string    `json:"hsn"`
	GSTRateBps     int       `json:"gst_rate_bps"`
	ReorderLevel   int64     `json:"reorder_level"`
	QuantityOnHand int64     `json:"quantity_on_hand"`
	IsActive       bool      `json:"is_active"`
	CreatedAt      time.Time `json:"created_at"`
}

// MaterialOptionDto is one entry of the packing-material picker.
type MaterialOptionDto struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Unit           string `json:"unit"`
	HSN            string `json:"hsn"`
	GSTRateBps     int    `json:"gst_rate_bps"`
	QuantityOnHand int64  `json:"quantity_on_hand"`
	IsActive       bool   `json:"is_active"`
}

// MaterialOptionsResponse is the answer of GET /materials/options.
type MaterialOptionsResponse struct {
	Items []MaterialOptionDto `json:"items"`
	// Truncated: more match than are listed; `q` narrows them.
	Truncated bool `json:"truncated"`
}

// MaterialRequest is the body of POST /materials; PATCH takes the same fields, all optional.
type MaterialRequest struct {
	Name         *string `json:"name"`
	Unit         *string `json:"unit"`
	HSN          *string `json:"hsn"`
	GSTRateBps   *int    `json:"gst_rate_bps"`
	ReorderLevel *int64  `json:"reorder_level"`
}

// MaterialAdjustRequest is the body of POST /materials/{id}/adjust: a signed count correction.
type MaterialAdjustRequest struct {
	Delta  int64  `json:"delta"`
	Reason string `json:"reason"`
}

// MovementDto is one row of a material's ledger.
type MovementDto struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind"`
	Quantity    int64     `json:"quantity"`
	OnHandAfter int64     `json:"on_hand_after"`
	Reference   string    `json:"reference"`
	OccurredAt  time.Time `json:"occurred_at"`
}

// ----- purchase orders --------------------------------------------------------------

// POLineDto is one line of a purchase order.
type POLineDto struct {
	LineNo          int    `json:"line_no"`
	Kind            string `json:"kind"`
	ItemID          string `json:"item_id"`
	Description     string `json:"description"`
	HSN             string `json:"hsn"`
	GSTRateBps      int    `json:"gst_rate_bps"`
	OrderedQty      int64  `json:"ordered_qty"`
	FreeQty         int64  `json:"free_qty"`
	RatePaise       int64  `json:"rate_paise"`
	ReceivedQty     int64  `json:"received_qty"`
	ReceivedFreeQty int64  `json:"received_free_qty"`
}

// PurchaseOrderDto is the wire shape of a purchase order.
type PurchaseOrderDto struct {
	ID           string         `json:"id"`
	Number       string         `json:"number"`
	SupplierID   string         `json:"supplier_id"`
	SupplierName string         `json:"supplier_name"`
	State        string         `json:"state"`
	ExpectedOn   *string        `json:"expected_on,omitzero"`
	Notes        string         `json:"notes"`
	Reason       string         `json:"reason"`
	Lines        []POLineDto    `json:"lines"`
	TotalPaise   int64          `json:"total_paise"`
	Receipts     []LinkedDocDto `json:"receipts"`
	Version      int64          `json:"version"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
}

// PurchaseOrderRowDto is one line of the order list.
type PurchaseOrderRowDto struct {
	ID           string    `json:"id"`
	Number       string    `json:"number"`
	SupplierID   string    `json:"supplier_id"`
	SupplierName string    `json:"supplier_name"`
	State        string    `json:"state"`
	ExpectedOn   *string   `json:"expected_on,omitzero"`
	TotalPaise   int64     `json:"total_paise"`
	CreatedAt    time.Time `json:"created_at"`
}

// POLineRequest is one line a person types on a purchase order.
type POLineRequest struct {
	Kind       string `json:"kind"`
	ItemID     string `json:"item_id"`
	OrderedQty int64  `json:"ordered_qty"`
	FreeQty    int64  `json:"free_qty"`
	RatePaise  int64  `json:"rate_paise"`
}

// PurchaseOrderRequest is the body of POST /orders.
type PurchaseOrderRequest struct {
	SupplierID string          `json:"supplier_id"`
	ExpectedOn string          `json:"expected_on"`
	Notes      string          `json:"notes"`
	Lines      []POLineRequest `json:"lines"`
}

// PurchaseOrderEditRequest is the body of PATCH /orders/{id}: a draft is edited whole, over the version read.
type PurchaseOrderEditRequest struct {
	PurchaseOrderRequest
	ExpectedVersion *int64 `json:"expected_version"`
}

// ReasonRequest is the body of the routes that take only why: an order's cancel and short-close, a credit
// application's reversal and a payment's cancellation.
type ReasonRequest struct {
	Reason string `json:"reason"`
}

// BillVersionRequest names the bill as the caller read it.
type BillVersionRequest struct {
	Version *int64 `json:"version"`
}

// ReviseBillRequest is the body of PUT /bills/{id}: the bill entered again, and the version edited.
type ReviseBillRequest struct {
	BillRequest
	BillVersionRequest
}

// ----- goods receipts ------------------------------------------------------------------

// ReceiptLineDto is one line of a goods receipt.
type ReceiptLineDto struct {
	LineNo      int     `json:"line_no"`
	Kind        string  `json:"kind"`
	ItemID      string  `json:"item_id"`
	Description string  `json:"description"`
	POLineNo    int     `json:"po_line_no"`
	HSN         string  `json:"hsn"`
	GSTRateBps  int     `json:"gst_rate_bps"`
	BatchNumber string  `json:"batch_number,omitzero"`
	MfgDate     *string `json:"mfg_date,omitzero"`
	ExpiryDate  *string `json:"expiry_date,omitzero"`
	MRPPaise    int64   `json:"mrp_paise"`
	RatePaise   int64   `json:"rate_paise"`
	ReceivedQty int64   `json:"received_qty"`
	FreeQty     int64   `json:"free_qty"`
	RejectedQty int64   `json:"rejected_qty"`
	BatchID     string  `json:"batch_id,omitzero"`
	BilledQty   int64   `json:"billed_qty"`
}

// GoodsReceiptDto is the wire shape of a goods receipt.
type GoodsReceiptDto struct {
	ID              string           `json:"id"`
	Number          string           `json:"number"`
	SupplierID      string           `json:"supplier_id"`
	SupplierName    string           `json:"supplier_name"`
	PurchaseOrderID string           `json:"purchase_order_id,omitzero"`
	SupplierRef     string           `json:"supplier_ref"`
	ReceivedOn      string           `json:"received_on"`
	Billing         string           `json:"billing"`
	Notes           string           `json:"notes"`
	Lines           []ReceiptLineDto `json:"lines"`
	Bills           []LinkedDocDto   `json:"bills"`
	// HasDebitNote: a live debit note names a unit of this receipt, so it cannot be cancelled.
	HasDebitNote bool      `json:"has_debit_note"`
	Version      int64     `json:"version"`
	CreatedAt    time.Time `json:"created_at"`
	// the saga: pending (Inventory has not answered) | received | failed, and cancelling | cancelled; stalled is a
	// pending receipt that has waited five minutes or more (derived, never stored); failure is why a failed receipt
	// failed
	Status  string             `json:"status"`
	Stalled bool               `json:"stalled"`
	Failure *ReceiptFailureDto `json:"failure,omitzero"`
	// Cancellation is the latest attempt to cancel the receipt, absent when none was made.
	Cancellation *ReceiptCancellationDto `json:"cancellation,omitzero"`
}

// ReceiptCancellationDto is a cancellation: under way (step), done (cancelled_at) or refused (failure_code, with
// the receipt received again).
type ReceiptCancellationDto struct {
	Reason             string     `json:"reason"`
	RequestedAt        time.Time  `json:"requested_at"`
	RequestedByName    string     `json:"requested_by_name"`
	Step               *string    `json:"step"`
	CancelledAt        *time.Time `json:"cancelled_at"`
	FailureCode        string     `json:"failure_code,omitzero"`
	FailureBatchNumber string     `json:"failure_batch_number,omitzero"`
	FailureShortQty    int64      `json:"failure_short_qty,omitzero"`
	// Stalled is a cancellation that has waited five minutes or more for its step (derived, never stored).
	Stalled bool `json:"stalled"`
}

// ReceiptFailureDto is why Inventory refused a receipt: the code, the line it refused and, for a printed-field
// refusal, the field and its code.
type ReceiptFailureDto struct {
	Code      string    `json:"code"`
	LineNo    int       `json:"line_no,omitzero"`
	Field     string    `json:"field,omitzero"`
	FieldCode string    `json:"field_code,omitzero"`
	FailedAt  time.Time `json:"failed_at"`
}

// GoodsReceiptRowDto is one line of the receipt list.
type GoodsReceiptRowDto struct {
	ID              string             `json:"id"`
	Number          string             `json:"number"`
	SupplierID      string             `json:"supplier_id"`
	SupplierName    string             `json:"supplier_name"`
	PurchaseOrderID string             `json:"purchase_order_id,omitzero"`
	SupplierRef     string             `json:"supplier_ref"`
	ReceivedOn      string             `json:"received_on"`
	Billing         string             `json:"billing"`
	CreatedAt       time.Time          `json:"created_at"`
	Status          string             `json:"status"`
	Stalled         bool               `json:"stalled"`
	Failure         *ReceiptFailureDto `json:"failure,omitzero"`
}

// ReceiptLineRequest is one line a person types on a goods receipt. Dates are YYYY-MM-DD; the expiry is
// the last day of the printed month.
type ReceiptLineRequest struct {
	Kind        string `json:"kind"`
	ItemID      string `json:"item_id"`
	POLineNo    int    `json:"po_line_no"`
	BatchNumber string `json:"batch_number"`
	MfgDate     string `json:"mfg_date"`
	ExpiryDate  string `json:"expiry_date"`
	MRPPaise    int64  `json:"mrp_paise"`
	RatePaise   int64  `json:"rate_paise"`
	ReceivedQty int64  `json:"received_qty"`
	FreeQty     int64  `json:"free_qty"`
	RejectedQty int64  `json:"rejected_qty"`
	// The maker printed on the batch, for a new batch of a medicine from a supplier that is not its
	// manufacturer (a manufacturer's receipt stamps the manufacturer itself). The name defaults to the
	// product's manufacturer; a new batch without either answers 422 validation_failed on the line.
	ManufacturerName           string `json:"manufacturer_name,omitempty"`
	ManufacturingLicenceNumber string `json:"manufacturing_licence_number,omitempty"`
}

// GoodsReceiptRequest is the body of POST /goods-receipts. purchase_order_id empty = a receipt without
// an order, allowed for a holder of purchase.receipts.direct.
type GoodsReceiptRequest struct {
	SupplierID      string               `json:"supplier_id"`
	PurchaseOrderID string               `json:"purchase_order_id"`
	SupplierRef     string               `json:"supplier_ref"`
	ReceivedOn      string               `json:"received_on"`
	Notes           string               `json:"notes"`
	Lines           []ReceiptLineRequest `json:"lines"`
}

// ----- bills and payables ---------------------------------------------------------------

// BillLineDto is one billed line with its tax by head.
type BillLineDto struct {
	GRNID       string `json:"grn_id"`
	GRNLineNo   int    `json:"grn_line_no"`
	Kind        string `json:"kind"`
	ItemID      string `json:"item_id"`
	Description string `json:"description"`
	HSN         string `json:"hsn"`
	GSTRateBps  int    `json:"gst_rate_bps"`
	Qty         int64  `json:"qty"`
	RatePaise   int64  `json:"rate_paise"`
	// GrossPaise is qty x rate; DiscountPaise what the three discounts took off it, leaving TaxablePaise.
	GrossPaise          int64 `json:"gross_paise"`
	TradeDiscountBps    int   `json:"trade_discount_bps"`
	SchemeDiscountPaise int64 `json:"scheme_discount_paise"`
	CashDiscountBps     int   `json:"cash_discount_bps"`
	DiscountPaise       int64 `json:"discount_paise"`
	TaxablePaise        int64 `json:"taxable_paise"`
	CGSTPaise           int64 `json:"cgst_paise"`
	SGSTPaise           int64 `json:"sgst_paise"`
	IGSTPaise           int64 `json:"igst_paise"`
	// DebitableQty is the billed units no live debit note has taken money for; only on a live bill that was read.
	DebitableQty *int64 `json:"debitable_qty,omitzero"`
}

// BillCancellationDto says why and by whom a bill was cancelled. ReceiptsReleased turns true once every
// receipt it billed has taken the quantities back (by event, shortly after the cancel).
type BillCancellationDto struct {
	Reason           string    `json:"reason"`
	CancelledAt      time.Time `json:"cancelled_at"`
	CancelledByName  string    `json:"cancelled_by_name"`
	ReceiptsReleased bool      `json:"receipts_released"`
}

// BillChargeDto is one header charge as entered, with the GST worked out on it (all zero without a slab).
type BillChargeDto struct {
	Kind        string `json:"kind"`
	Label       string `json:"label"`
	AmountPaise int64  `json:"amount_paise"`
	GSTRateBps  *int   `json:"gst_rate_bps"`
	CGSTPaise   int64  `json:"cgst_paise"`
	SGSTPaise   int64  `json:"sgst_paise"`
	IGSTPaise   int64  `json:"igst_paise"`
}

// BillPreviewDto is what posting an unsaved bill would store: the money fields of [BillDto].
type BillPreviewDto struct {
	ITCEligible         bool            `json:"itc_eligible"`
	SupplierState       string          `json:"supplier_state"`
	CompanyState        string          `json:"company_state"`
	Lines               []BillLineDto   `json:"lines"`
	TaxablePaise        int64           `json:"taxable_paise"`
	CGSTPaise           int64           `json:"cgst_paise"`
	SGSTPaise           int64           `json:"sgst_paise"`
	IGSTPaise           int64           `json:"igst_paise"`
	RoundOffPaise       int64           `json:"round_off_paise"`
	Charges             []BillChargeDto `json:"charges"`
	DiscountPaise       int64           `json:"discount_paise"`
	ChargesTaxablePaise int64           `json:"charges_taxable_paise"`
	ChargesExemptPaise  int64           `json:"charges_exempt_paise"`
	TCSPaise            int64           `json:"tcs_paise"`
	TotalPaise          int64           `json:"total_paise"`
	// ComputedTotalPaise is the total before round-off.
	ComputedTotalPaise         int64 `json:"computed_total_paise"`
	InvoiceTotalTolerancePaise int64 `json:"invoice_total_tolerance_paise"`
	// InvoiceTotalWithinTolerance is absent without an invoice total; false is a bill posting would refuse.
	InvoiceTotalWithinTolerance *bool `json:"invoice_total_within_tolerance,omitzero"`
}

// BillDto is the wire shape of a purchase bill.
type BillDto struct {
	ID            string        `json:"id"`
	Number        string        `json:"number"`
	SupplierID    string        `json:"supplier_id"`
	SupplierName  string        `json:"supplier_name"`
	InvoiceNo     string        `json:"invoice_no"`
	FiscalYear    string        `json:"fiscal_year"`
	BillDate      string        `json:"bill_date"`
	DueOn         string        `json:"due_on"`
	Review        string        `json:"review"`
	ITCEligible   bool          `json:"itc_eligible"`
	SupplierState string        `json:"supplier_state"`
	CompanyState  string        `json:"company_state"`
	Lines         []BillLineDto `json:"lines"`
	TaxablePaise  int64         `json:"taxable_paise"`
	CGSTPaise     int64         `json:"cgst_paise"`
	SGSTPaise     int64         `json:"sgst_paise"`
	IGSTPaise     int64         `json:"igst_paise"`
	RoundOffPaise int64         `json:"round_off_paise"`
	// taxable_paise includes charges_taxable_paise; total_paise adds charges_exempt_paise and tcs_paise.
	Charges             []BillChargeDto `json:"charges"`
	DiscountPaise       int64           `json:"discount_paise"`
	ChargesTaxablePaise int64           `json:"charges_taxable_paise"`
	ChargesExemptPaise  int64           `json:"charges_exempt_paise"`
	TCSPaise            int64           `json:"tcs_paise"`
	TotalPaise          int64           `json:"total_paise"`
	PaidPaise           int64           `json:"paid_paise"`
	DebitedPaise        int64           `json:"debited_paise"`
	OutstandingPaise    int64           `json:"outstanding_paise"`
	// CreatedBy is who entered the bill; VarianceAcceptedBy who released it when it was held (never the same person).
	CreatedBy          string     `json:"created_by_membership_id"`
	VarianceAcceptedBy string     `json:"variance_accepted_by_membership_id,omitzero"`
	VarianceAcceptedAt *time.Time `json:"variance_accepted_at,omitzero"`
	// Status is `live` or `cancelled`; a cancelled bill owes nothing and carries its cancellation.
	Status       string               `json:"status"`
	Cancellation *BillCancellationDto `json:"cancellation,omitzero"`
	Version      int64                `json:"version"`
	CreatedAt    time.Time            `json:"created_at"`
	UpdatedAt    time.Time            `json:"updated_at"`
}

// BillRowDto is one line of the bill list.
type BillRowDto struct {
	ID               string    `json:"id"`
	Number           string    `json:"number"`
	SupplierID       string    `json:"supplier_id"`
	SupplierName     string    `json:"supplier_name"`
	InvoiceNo        string    `json:"invoice_no"`
	BillDate         string    `json:"bill_date"`
	DueOn            string    `json:"due_on"`
	Review           string    `json:"review"`
	Status           string    `json:"status"`
	TotalPaise       int64     `json:"total_paise"`
	OutstandingPaise int64     `json:"outstanding_paise"`
	CreatedAt        time.Time `json:"created_at"`
}

// PayableRowDto is one open bill of the payables list; days_past_due is negative until the due date. kind is
// `bill` or `opening_bill` (what was owed at the cut-over: no number, its old number in invoice_no).
type PayableRowDto struct {
	Kind             string `json:"kind"`
	ID               string `json:"id"`
	Number           string `json:"number"`
	SupplierID       string `json:"supplier_id"`
	SupplierName     string `json:"supplier_name"`
	InvoiceNo        string `json:"invoice_no"`
	BillDate         string `json:"bill_date"`
	DueOn            string `json:"due_on"`
	Review           string `json:"review"`
	TotalPaise       int64  `json:"total_paise"`
	OutstandingPaise int64  `json:"outstanding_paise"`
	DaysPastDue      int    `json:"days_past_due"`
	// SupplierCreditPaise is the supplier's credit still to apply (payments on account, opening credits, debit notes with no
	// bill): when above 0 a bill of theirs could be settled from it. The job-work summary's due bills do not read it (0).
	SupplierCreditPaise int64 `json:"supplier_credit_paise"`
}

// BucketDto is a count of open bills and what they owe.
type BucketDto struct {
	Count       int64 `json:"count"`
	AmountPaise int64 `json:"amount_paise"`
}

// AgeingDto is the payables by days past due: not yet due, 1-15, 16-30, 31-60, over 60.
type AgeingDto struct {
	NotDue     BucketDto `json:"not_due"`
	Days1To15  BucketDto `json:"days_1_15"`
	Days16To30 BucketDto `json:"days_16_30"`
	Days31To60 BucketDto `json:"days_31_60"`
	Over60     BucketDto `json:"over_60"`
	DueSoon    BucketDto `json:"due_soon"`
}

// BillLineRequest is one received line a bill takes. An empty rate takes the receipt's rate.
type BillLineRequest struct {
	GRNID     string `json:"grn_id"`
	GRNLineNo int    `json:"grn_line_no"`
	Qty       int64  `json:"qty"`
	// RatePaise absent takes the receipt line's rate; 0 bills the line free.
	RatePaise *int64 `json:"rate_paise"`
	// The discounts come off qty x rate in the order trade (bps), scheme (paise), cash (bps of what is left).
	TradeDiscountBps    int   `json:"trade_discount_bps"`
	SchemeDiscountPaise int64 `json:"scheme_discount_paise"`
	CashDiscountBps     int   `json:"cash_discount_bps"`
}

// BillChargeRequest is one charge on the invoice header: kind freight, packing, insurance or other (which needs a
// label). A null or absent gst_rate_bps is a charge without GST.
type BillChargeRequest struct {
	Kind        string `json:"kind"`
	Label       string `json:"label"`
	AmountPaise int64  `json:"amount_paise"`
	GSTRateBps  *int   `json:"gst_rate_bps"`
}

// BillRequest is the body of POST /bills. itc_eligible defaults to true (always false for a supplier
// without a GSTIN); invoice_total_paise, the total printed on the supplier's invoice, is required.
type BillRequest struct {
	SupplierID        string              `json:"supplier_id"`
	InvoiceNo         string              `json:"invoice_no"`
	BillDate          string              `json:"bill_date"`
	ITCEligible       *bool               `json:"itc_eligible"`
	InvoiceTotalPaise *int64              `json:"invoice_total_paise"`
	Lines             []BillLineRequest   `json:"lines"`
	Charges           []BillChargeRequest `json:"charges"`
	TCSPaise          int64               `json:"tcs_paise"`
}

// ----- payments ---------------------------------------------------------------------------

// ApplicationLineDto is one credit application asked for: an amount of the source's credit set against one
// target, a bill (target_kind "bill") or an opening payable that owes (target_kind "opening", what was owed at the
// cut-over).
type ApplicationLineDto struct {
	TargetKind  string `json:"target_kind"`
	TargetID    string `json:"target_id"`
	AmountPaise int64  `json:"amount_paise"`
}

// CreditApplicationRequest is the body of POST /credit-applications: set a supplier's credit (source_kind
// "payment": its money on account; "opening": an opening credit; "debit_note": an issued note that names no bill)
// against what the company owes that supplier. applied_on (YYYY-MM-DD) defaults to the business day.
type CreditApplicationRequest struct {
	PartyID      string               `json:"party_id"`
	SourceKind   string               `json:"source_kind"`
	SourceID     string               `json:"source_id"`
	AppliedOn    string               `json:"applied_on"`
	Applications []ApplicationLineDto `json:"applications"`
}

// PaymentDto is the wire shape of a supplier payment. applied_paise is what its credit applications set against
// bills and opening payables (amount - on account); a cancelled payment keeps its number, with cancelled_at and
// cancel_reason, and its money no longer counts.
type PaymentDto struct {
	ID             string     `json:"id"`
	Number         string     `json:"number"`
	SupplierID     string     `json:"supplier_id"`
	SupplierName   string     `json:"supplier_name"`
	AmountPaise    int64      `json:"amount_paise"`
	Method         string     `json:"method"`
	Reference      string     `json:"reference"`
	PaidOn         string     `json:"paid_on"`
	OnAccountPaise int64      `json:"on_account_paise"`
	AppliedPaise   int64      `json:"applied_paise"`
	CancelledAt    *time.Time `json:"cancelled_at"`
	CancelReason   string     `json:"cancel_reason"`
	CreatedAt      time.Time  `json:"created_at"`
	// CreatedBySupport is whether LeadKart support recorded the payment inside the company's operator scope (the person is
	// never named, as CreditApplicationDto.created_by_support).
	CreatedBySupport bool `json:"created_by_support"`
}

// PaymentRowDto is one line of the payment list.
type PaymentRowDto struct {
	ID             string    `json:"id"`
	Number         string    `json:"number"`
	SupplierID     string    `json:"supplier_id"`
	SupplierName   string    `json:"supplier_name"`
	AmountPaise    int64     `json:"amount_paise"`
	Method         string    `json:"method"`
	Reference      string    `json:"reference"`
	PaidOn         string    `json:"paid_on"`
	OnAccountPaise int64     `json:"on_account_paise"`
	CreatedAt      time.Time `json:"created_at"`
	// CancelledAt is set once the payment was cancelled: it stays listed, its money no longer counted; null while it stands.
	CancelledAt *time.Time `json:"cancelled_at"`
}

// PaymentRequest is the body of POST /payments: the payment and what it settles at once (credit applications
// from it); the rest is on account.
type PaymentRequest struct {
	SupplierID   string               `json:"supplier_id"`
	AmountPaise  int64                `json:"amount_paise"`
	Method       string               `json:"method"`
	Reference    string               `json:"reference"`
	PaidOn       string               `json:"paid_on"`
	Applications []ApplicationLineDto `json:"applications"`
}

// ----- debit notes -----------------------------------------------------------------------

// DebitNoteLineDto is one debited item as the server stamped it: from the receipt line its batch came in
// on (a goods return) or from the bill line it names (short, rate difference), with the tax by head.
type DebitNoteLineDto struct {
	LineNo       int    `json:"line_no"`
	ProductID    string `json:"product_id,omitzero"`
	BatchID      string `json:"batch_id,omitzero"`
	GRNID        string `json:"grn_id,omitzero"`
	GRNLineNo    int    `json:"grn_line_no,omitzero"`
	BillLineNo   int    `json:"bill_line_no,omitzero"`
	Description  string `json:"description"`
	HSN          string `json:"hsn"`
	GSTRateBps   int    `json:"gst_rate_bps"`
	Qty          int64  `json:"qty"`
	RatePaise    int64  `json:"rate_paise"`
	TaxablePaise int64  `json:"taxable_paise"`
	CGSTPaise    int64  `json:"cgst_paise"`
	SGSTPaise    int64  `json:"sgst_paise"`
	IGSTPaise    int64  `json:"igst_paise"`
}

// DebitNoteDto is the wire shape of a debit note.
type DebitNoteDto struct {
	ID                string `json:"id"`
	Number            string `json:"number"`
	SupplierID        string `json:"supplier_id"`
	SupplierName      string `json:"supplier_name"`
	BillID            string `json:"bill_id,omitzero"`
	Reason            string `json:"reason"`
	SupplierCreditRef string `json:"supplier_credit_ref"`
	// SupplierCreditDate and SupplierCreditPaise are the supplier's own credit note, once recorded.
	SupplierCreditDate  *string            `json:"supplier_credit_date,omitzero"`
	SupplierCreditPaise int64              `json:"supplier_credit_paise,omitzero"`
	SupplierCreditTax   []CreditNoteTaxDto `json:"supplier_credit_tax,omitzero"`
	NoteDate            string             `json:"note_date"`
	ReasonText          string             `json:"reason_text"`
	Lines               []DebitNoteLineDto `json:"lines"`
	TaxablePaise        int64              `json:"taxable_paise"`
	CGSTPaise           int64              `json:"cgst_paise"`
	SGSTPaise           int64              `json:"sgst_paise"`
	IGSTPaise           int64              `json:"igst_paise"`
	// RoundOffPaise is the bill's invoice round-off, on the note that debits its last units (else 0); signed, inside AmountPaise.
	RoundOffPaise int64 `json:"round_off_paise"`
	AmountPaise   int64 `json:"amount_paise"`
	// UnappliedPaise is the credit an issued note that names no bill still holds to apply (0 for any other note).
	UnappliedPaise int64     `json:"unapplied_paise"`
	Version        int64     `json:"version"`
	CreatedAt      time.Time `json:"created_at"`
	// the saga: pending | issued | failed; a short or rate_difference note is issued at once
	Status  string               `json:"status"`
	Stalled bool                 `json:"stalled"`
	Failure *DebitNoteFailureDto `json:"failure,omitzero"`
	// CancelledAt and CancelReason are set on a cancelled note, which stays listed.
	CancelledAt  *time.Time `json:"cancelled_at,omitzero"`
	CancelReason string     `json:"cancel_reason,omitzero"`
}

// DebitNoteFailureDto is why Inventory refused to send a note's goods back: the code and the batch it named.
type DebitNoteFailureDto struct {
	Code     string    `json:"code"`
	BatchID  string    `json:"batch_id,omitzero"`
	FailedAt time.Time `json:"failed_at"`
}

// DebitNoteLineRequest is what the caller states of one line; the server stamps the rest. A goods return
// (expired, damaged) names batch_id (product_id optional, checked); a short or rate_difference line names
// bill_line_no of the note's bill, and a rate_difference line states rate_paise (the difference per unit).
type DebitNoteLineRequest struct {
	BatchID     string `json:"batch_id,omitzero"`
	ProductID   string `json:"product_id,omitzero"`
	BillLineNo  int    `json:"bill_line_no,omitzero"`
	Description string `json:"description,omitzero"`
	Qty         int64  `json:"qty"`
	RatePaise   int64  `json:"rate_paise,omitzero"`
}

// DebitNoteRowDto is one line of the debit-note list.
type DebitNoteRowDto struct {
	ID                string               `json:"id"`
	Number            string               `json:"number"`
	SupplierID        string               `json:"supplier_id"`
	SupplierName      string               `json:"supplier_name"`
	BillID            string               `json:"bill_id,omitzero"`
	Reason            string               `json:"reason"`
	SupplierCreditRef string               `json:"supplier_credit_ref"`
	AmountPaise       int64                `json:"amount_paise"`
	NoteDate          string               `json:"note_date"`
	CreatedAt         time.Time            `json:"created_at"`
	Status            string               `json:"status"`
	Stalled           bool                 `json:"stalled"`
	Failure           *DebitNoteFailureDto `json:"failure,omitzero"`
}

// DebitNoteRequest is the body of POST /debit-notes. An expired or damaged note names the batch of each
// line; a short or rate_difference note names a bill and its lines (no stock lines).
type DebitNoteRequest struct {
	SupplierID string `json:"supplier_id"`
	BillID     string `json:"bill_id"`
	Reason     string `json:"reason"`
	// NoteDate is the day the note is dated, today when left out; never before the bill's date.
	NoteDate   string                 `json:"note_date,omitzero"`
	ReasonText string                 `json:"reason_text,omitzero"`
	Lines      []DebitNoteLineRequest `json:"lines"`
}

// CreditNoteTaxDto is one rate's part of the supplier's credit note; the share of lines whose input tax could not
// be claimed is its own row.
type CreditNoteTaxDto struct {
	GSTRateBps    int   `json:"gst_rate_bps"`
	TaxablePaise  int64 `json:"taxable_paise"`
	CGSTPaise     int64 `json:"cgst_paise"`
	SGSTPaise     int64 `json:"sgst_paise"`
	IGSTPaise     int64 `json:"igst_paise"`
	ITCIneligible bool  `json:"itc_ineligible"`
}

// CreditNoteTaxRequest is what the supplier's credit note shows at one rate.
type CreditNoteTaxRequest struct {
	GSTRateBps   int   `json:"gst_rate_bps"`
	TaxablePaise int64 `json:"taxable_paise"`
	CGSTPaise    int64 `json:"cgst_paise"`
	SGSTPaise    int64 `json:"sgst_paise"`
	IGSTPaise    int64 `json:"igst_paise"`
}

// CreditNoteRequest is the body of POST /debit-notes/{id}/credit-notes: the supplier's credit note, sent
// again to correct it.
type CreditNoteRequest struct {
	SupplierCreditRef string `json:"supplier_credit_ref"`
	CreditNoteDate    string `json:"credit_note_date"`
	AmountPaise       int64  `json:"amount_paise"`
	// Tax is the credit note's value by rate; it sums to AmountPaise, less the credit note's round-off.
	Tax []CreditNoteTaxRequest `json:"tax"`
}

// ----- job work ------------------------------------------------------------------------------

// ChallanLineDto is one material sent on a job-work challan.
type ChallanLineDto struct {
	LineNo      int    `json:"line_no"`
	MaterialID  string `json:"material_id"`
	Description string `json:"description"`
	HSN         string `json:"hsn"`
	UQC         string `json:"uqc"`
	GSTRateBps  int    `json:"gst_rate_bps"`
	GoodsType   string `json:"goods_type"`
	QtySent     int64  `json:"qty_sent"`
	ValuePaise  int64  `json:"value_paise"`
	QtyReturned int64  `json:"qty_returned"`
	QtyConsumed int64  `json:"qty_consumed"`
	QtyLost     int64  `json:"qty_lost"`
	Balance     int64  `json:"balance"`
}

// ChallanReceiptLineDto is the part of a challan line a receipt takes back, books as consumed, or books
// as lost or wasted (ITC-04 table 5A).
type ChallanReceiptLineDto struct {
	LineNo      int   `json:"line_no"`
	QtyReturned int64 `json:"qty_returned"`
	QtyConsumed int64 `json:"qty_consumed"`
	QtyLost     int64 `json:"qty_lost"`
}

// ChallanReceiptDto is one receipt against a challan.
type ChallanReceiptDto struct {
	ReceiptNo       int                     `json:"receipt_no"`
	ReceivedOn      string                  `json:"received_on"`
	ChallanRef      string                  `json:"challan_ref"`
	ChallanDate     string                  `json:"challan_date"`
	NatureOfJobWork string                  `json:"nature_of_job_work"`
	Lines           []ChallanReceiptLineDto `json:"lines"`
	FGDescription   string                  `json:"fg_description"`
	FGQty           int64                   `json:"fg_qty"`
	GRNID           string                  `json:"grn_id,omitzero"`
	// CancelledAt is set once the receipt was cancelled: it stays listed and counts nowhere.
	CancelledAt  *time.Time `json:"cancelled_at"`
	CancelReason string     `json:"cancel_reason"`
}

// ChallanDto is the wire shape of a job-work challan.
type ChallanDto struct {
	ID            string              `json:"id"`
	Number        string              `json:"number"`
	JobWorkerID   string              `json:"job_worker_id"`
	JobWorkerName string              `json:"job_worker_name"`
	ChallanDate   string              `json:"challan_date"`
	ReturnDueOn   string              `json:"return_due_on"`
	Purpose       string              `json:"purpose"`
	State         string              `json:"state"`
	Lines         []ChallanLineDto    `json:"lines"`
	Receipts      []ChallanReceiptDto `json:"receipts"`
	TotalValue    int64               `json:"total_value_paise"`
	Version       int64               `json:"version"`
	CreatedAt     time.Time           `json:"created_at"`
	UpdatedAt     time.Time           `json:"updated_at"`
	// CancelledAt is set once the challan was cancelled; null while it stands.
	CancelledAt  *time.Time `json:"cancelled_at"`
	CancelReason string     `json:"cancel_reason"`
}

// ChallanRowDto is one line of the challan list.
type ChallanRowDto struct {
	ID            string    `json:"id"`
	Number        string    `json:"number"`
	JobWorkerID   string    `json:"job_worker_id"`
	JobWorkerName string    `json:"job_worker_name"`
	ChallanDate   string    `json:"challan_date"`
	State         string    `json:"state"`
	ValuePaise    int64     `json:"value_paise"`
	CreatedAt     time.Time `json:"created_at"`
}

// ChallanLineRequest is one material a person sends on a challan.
type ChallanLineRequest struct {
	MaterialID string `json:"material_id"`
	QtySent    int64  `json:"qty_sent"`
	ValuePaise int64  `json:"value_paise"`
}

// ChallanRequest is the body of POST /job-work.
type ChallanRequest struct {
	JobWorkerID string               `json:"job_worker_id"`
	ChallanDate string               `json:"challan_date"`
	Purpose     string               `json:"purpose"`
	Lines       []ChallanLineRequest `json:"lines"`
}

// ChallanReceiptRequest is the body of POST /job-work/{id}/receipts.
type ChallanReceiptRequest struct {
	ReceivedOn string `json:"received_on"`
	ChallanRef string `json:"challan_ref"`
	// ChallanDate is the job worker's challan date (YYYY-MM-DD; absent = received_on); NatureOfJobWork
	// what it did (ITC-04 table 5A).
	ChallanDate     string                  `json:"challan_date,omitzero"`
	NatureOfJobWork string                  `json:"nature_of_job_work,omitzero"`
	Lines           []ChallanReceiptLineDto `json:"lines"`
	FGDescription   string                  `json:"fg_description"`
	FGQty           int64                   `json:"fg_qty"`
	GRNID           string                  `json:"grn_id"`
}

// BalanceDto is what one job worker holds of one material.
type BalanceDto struct {
	JobWorkerID       string  `json:"job_worker_id"`
	JobWorkerName     string  `json:"job_worker_name"`
	MaterialID        string  `json:"material_id"`
	Description       string  `json:"description"`
	UQC               string  `json:"uqc"`
	QtySent           int64   `json:"qty_sent"`
	QtyReturned       int64   `json:"qty_returned"`
	QtyConsumed       int64   `json:"qty_consumed"`
	QtyLost           int64   `json:"qty_lost"`
	Balance           int64   `json:"balance"`
	OldestChallanDate *string `json:"oldest_challan_date,omitzero"`
}

// BalancesResponse is the answer of GET /job-work/balances.
type BalancesResponse struct {
	Items []BalanceDto `json:"items"`
	// Truncated: more balances exist than the list holds; filter by job worker.
	Truncated bool `json:"truncated"`
}

// Itc04SentDto is one row of ITC-04 table 4 (goods sent to a job worker).
type Itc04SentDto struct {
	ChallanNo   string `json:"challan_no"`
	ChallanDate string `json:"challan_date"`
	GSTIN       string `json:"job_worker_gstin"`
	StateCode   string `json:"job_worker_state_code"`
	JobWorker   string `json:"job_worker"`
	LineNo      int    `json:"line_no"`
	Description string `json:"description"`
	HSN         string `json:"hsn"`
	UQC         string `json:"uqc"`
	Qty         int64  `json:"qty"`
	ValuePaise  int64  `json:"value_paise"`
	GSTRateBps  int    `json:"gst_rate_bps"`
	// GoodsType is inputs or capital_goods; the rates are each head's rate in basis points.
	GoodsType string `json:"goods_type"`
	IGSTBps   int    `json:"igst_rate_bps"`
	CGSTBps   int    `json:"cgst_rate_bps"`
	SGSTBps   int    `json:"sgst_rate_bps"`
	CessBps   int    `json:"cess_rate_bps"`
}

// Itc04ReceivedDto is one row of ITC-04 table 5A (goods received back from a job worker).
type Itc04ReceivedDto struct {
	ChallanNo   string `json:"challan_no"`
	ChallanDate string `json:"challan_date"`
	GSTIN       string `json:"job_worker_gstin"`
	StateCode   string `json:"job_worker_state_code"`
	JobWorker   string `json:"job_worker"`
	ReceiptNo   int    `json:"receipt_no"`
	ReceivedOn  string `json:"received_on"`
	ReceiptRef  string `json:"receipt_ref"`
	// JobWorkerChallanDate is the date of the job worker's challan (receipt_ref).
	JobWorkerChallanDate string `json:"job_worker_challan_date"`
	NatureOfJobWork      string `json:"nature_of_job_work"`
	LineNo               int    `json:"line_no"`
	Description          string `json:"description"`
	HSN                  string `json:"hsn"`
	UQC                  string `json:"uqc"`
	QtyReturned          int64  `json:"qty_returned"`
	QtyConsumed          int64  `json:"qty_consumed"`
	QtyLost              int64  `json:"qty_lost"`
}

// Itc04Dto is the return of goods sent to and received from job workers for a period.
type Itc04Dto struct {
	From     string             `json:"from"`
	To       string             `json:"to"`
	Sent     []Itc04SentDto     `json:"sent"`
	Received []Itc04ReceivedDto `json:"received"`
}

// ----- summary ----------------------------------------------------------------------------------

// SummaryDto is the Purchase landing and the facts the Home widgets are built from. Each section is
// present only for a caller who may read it: the orders with purchase.orders.read, the billing queue
// (receipts to bill, bills held) with purchase.bills.read, the payables (ageing, due) with
// purchase.payments.read, the packing material with purchase.materials.read. Absent = not yours.
type SummaryDto struct {
	OrdersAwaiting        *int64                 `json:"orders_awaiting,omitzero"`
	OrdersLate            *int64                 `json:"orders_late,omitzero"`
	OrdersDueToday        *int64                 `json:"orders_due_today,omitzero"`
	ReceiptsToBill        *int64                 `json:"receipts_to_bill,omitzero"`
	BillsHeld             *int64                 `json:"bills_held,omitzero"`
	MaterialsBelowReorder *int64                 `json:"materials_below_reorder,omitzero"`
	Ageing                *AgeingDto             `json:"ageing,omitzero"`
	Awaiting              *[]PurchaseOrderRowDto `json:"awaiting,omitzero"`
	Due                   *[]PayableRowDto       `json:"due,omitzero"`
}

// CreditApplicationDto is one entry of the credit-application list: an application of a supplier's credit to a bill
// or an opening payable, or a reversal (reverses_id) undoing one. source_number and target_number are the documents'
// numbers as people know them: PAY-0001 and DN-0001 in the company series, a bill's invoice number, an opening
// payable's own number (maybe empty). The author is the member (created_by_membership_id), or LeadKart support
// (created_by_support, the operator person inside the company's operator scope, never named).
type CreditApplicationDto struct {
	ID                    string    `json:"id"`
	PartyID               string    `json:"party_id"`
	SourceKind            string    `json:"source_kind"`
	SourceID              string    `json:"source_id"`
	SourceNumber          string    `json:"source_number"`
	TargetKind            string    `json:"target_kind"`
	TargetID              string    `json:"target_id"`
	TargetNumber          string    `json:"target_number"`
	AmountPaise           int64     `json:"amount_paise"`
	AppliedOn             string    `json:"applied_on"`
	ReversesID            string    `json:"reverses_id,omitzero"`
	ReversedByID          string    `json:"reversed_by_id,omitzero"`
	Reason                string    `json:"reason"`
	CreatedAt             time.Time `json:"created_at"`
	CreatedByMembershipID string    `json:"created_by_membership_id,omitzero"`
	CreatedBySupport      bool      `json:"created_by_support"`
}

// SupplierCreditDto is one credit of a supplier still to apply: a payment's money on account, an opening payable
// below zero, or an issued debit note that names no bill.
type SupplierCreditDto struct {
	SourceKind     string `json:"source_kind"`
	SourceID       string `json:"source_id"`
	Number         string `json:"number"`
	Date           string `json:"date"`
	AvailablePaise int64  `json:"available_paise"`
}

// SupplierCreditsDto is what stands to the company's credit with a supplier: its credits, oldest date first, and
// their sum (the supplier's on_account_paise).
type SupplierCreditsDto struct {
	CreditToApplyPaise int64               `json:"credit_to_apply_paise"`
	Credits            []SupplierCreditDto `json:"credits"`
}

// SortedListResponse is a list that answers the sort it applied (ADR 0089): the keyset envelope beside `sort`.
type SortedListResponse[T any] struct { // arch-test:bare-any-generic — a JSON envelope; T is only marshalled.
	Items      []T    `json:"items"`
	HasMore    bool   `json:"has_more"`
	NextCursor string `json:"next_cursor,omitempty"`
	// Sort is the sort the list applied ("date:desc"), the default when none was asked.
	Sort string `json:"sort"`
}
