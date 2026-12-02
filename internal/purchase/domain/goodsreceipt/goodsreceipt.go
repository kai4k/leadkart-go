// Package goodsreceipt owns the [GoodsReceipt] aggregate (GRN): goods that arrived from a supplier,
// against a purchase order or, for a holder of the PO-less permission, without one.
//
// A receipt is written once; its lines are never edited. Only its billing progress moves (how much
// of each line a purchase bill has taken), which is what "receipts pending for bill" lists.
//
// A medicine line carries the maker's batch number, the printed MFG and expiry, the MRP, the rate,
// the accepted quantity, the free (scheme) quantity and the rejected quantity. Rejected units never
// enter stock; they go back with the truck. A packing-material line carries a quantity only.
package goodsreceipt

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/validate"
)

// Errors of the aggregate.
var (
	// ErrInvalid is the sentinel for constructor and mutator invariant violations (422).
	ErrInvalid = errors.New("goodsreceipt: invalid")
	// ErrOverBilled — a bill would take more of a line than was received and not yet billed (409).
	ErrOverBilled = errors.New("goodsreceipt: more billed than received")
	// ErrDuplicate — the same delivery is already booked (409 duplicate_receipt); the error is a
	// [*DuplicateError] naming the receipt that booked it.
	ErrDuplicate = errors.New("goodsreceipt: this delivery is already booked")
)

// DuplicateError names the receipt that already booked a delivery.
type DuplicateError struct {
	// NumberSeq is the sequence of the existing receipt (GRN-0007); 0 when it could not be read.
	NumberSeq int64
}

func (e *DuplicateError) Error() string {
	return fmt.Sprintf("%s (receipt %d)", ErrDuplicate, e.NumberSeq)
}

// Is matches [ErrDuplicate].
func (e *DuplicateError) Is(target error) bool { return target == ErrDuplicate }

// RefKey normalises the supplier's challan or invoice number (the duplicate guard's key).
func RefKey(ref string) string { return validate.DocKey(ref) }

// LineKey names one delivered line for the duplicate guard: the order line received (and the batch),
// or, without an order, the item and the batch. One delivery (supplier, challan, line key) is booked once,
// whichever team books it.
func LineKey(purchaseOrderID string, poLineNo int, kind LineKind, itemID, batchNumber string) string {
	batch := validate.DocKey(batchNumber)
	if purchaseOrderID != "" && poLineNo > 0 {
		return fmt.Sprintf("po:%s:%d:%s", purchaseOrderID, poLineNo, batch)
	}
	return fmt.Sprintf("item:%s:%s:%s", kind, itemID, batch)
}

// MaxLines bounds a document.
const MaxLines = 200

// ID is the goods receipt primary key (UUIDv7).
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// LineKind says what a line received.
type LineKind string

// The two kinds of line.
const (
	LineProduct  LineKind = "product"
	LineMaterial LineKind = "material"
)

// Billing is how far purchase bills have taken the receipt.
type Billing string

// The closed set of billing states; they match the CHECK of purchase.goods_receipts.billing. A receipt of
// rejected units only has nothing to bill and never waits for a bill.
const (
	Unbilled      Billing = "unbilled"
	PartBilled    Billing = "part_billed"
	Billed        Billing = "billed"
	NothingToBill Billing = "nothing_to_bill"
)

// Line is one received item.
type Line struct {
	LineNo      int       `json:"line_no"`
	Kind        LineKind  `json:"kind"`
	ItemID      string    `json:"item_id"`
	Description string    `json:"description"`
	POLineNo    int       `json:"po_line_no"` // 0 when the receipt has no order
	HSN         string    `json:"hsn"`
	GSTRateBps  int       `json:"gst_rate_bps"`
	BatchNumber string    `json:"batch_number,omitempty"`
	MfgDate     time.Time `json:"mfg_date,omitzero"`
	ExpiryDate  time.Time `json:"expiry_date,omitzero"`
	MRPPaise    int64     `json:"mrp_paise"`
	RatePaise   int64     `json:"rate_paise"`
	ReceivedQty int64     `json:"received_qty"` // accepted
	FreeQty     int64     `json:"free_qty"`
	RejectedQty int64     `json:"rejected_qty"`
	BatchID     string    `json:"batch_id,omitempty"` // the Inventory batch the stock went into
	BilledQty   int64     `json:"billed_qty"`
}

// LandedRatePaise is the cost of one unit once the free units are counted: rate × qty / (qty + free),
// rounded half up. A receipt with no free units costs its rate.
func (l Line) LandedRatePaise() int64 {
	total := l.ReceivedQty + l.FreeQty
	if total <= 0 || l.FreeQty == 0 {
		return l.RatePaise
	}
	return (l.RatePaise*l.ReceivedQty*2 + total) / (total * 2)
}

// Unbilled is what a bill may still take of the line.
func (l Line) Unbilled() int64 { return l.ReceivedQty - l.BilledQty }

// LineInput is the editable part of a line.
type LineInput struct {
	Kind        LineKind
	ItemID      string
	Description string
	POLineNo    int
	HSN         string
	GSTRateBps  int
	BatchNumber string
	MfgDate     time.Time
	ExpiryDate  time.Time
	MRPPaise    int64
	RatePaise   int64
	ReceivedQty int64
	FreeQty     int64
	RejectedQty int64
}

// BillQty is the quantity a bill takes of one line.
type BillQty struct {
	LineNo int
	Qty    int64
}

// NewInput is the constructor input.
type NewInput struct {
	ID         ID
	TenantID   tenant.ID
	NumberSeq  int64
	Actor      membership.ID
	SupplierID string
	// PurchaseOrderID is empty for a receipt without an order.
	PurchaseOrderID string
	SupplierRef     string
	ReceivedOn      time.Time
	Notes           string
	Lines           []LineInput
	Now             time.Time
}

// GoodsReceipt is the aggregate root.
type GoodsReceipt struct {
	id              ID
	tenantID        tenant.ID
	numberSeq       int64
	supplierID      string
	purchaseOrderID string
	supplierRef     string
	receivedOn      time.Time
	billing         Billing
	notes           string
	lines           []Line
	version         int64
	createdAt       time.Time
	createdBy       membership.ID
	events          []Event
}

func buildLines(in []LineInput) ([]Line, error) {
	if len(in) == 0 || len(in) > MaxLines {
		return nil, fmt.Errorf("%w: between 1 and %d lines are required", ErrInvalid, MaxLines)
	}
	out := make([]Line, 0, len(in))
	for i, l := range in {
		n := i + 1
		built, err := buildLine(n, l)
		if err != nil {
			return nil, err
		}
		out = append(out, built)
	}
	return out, nil
}

func buildLine(n int, l LineInput) (Line, error) {
	pre := fmt.Sprintf("line %d", n)
	if l.Kind != LineProduct && l.Kind != LineMaterial {
		return Line{}, fmt.Errorf("%w: %s: kind %q unknown", ErrInvalid, pre, l.Kind)
	}
	if err := validate.UUID(ErrInvalid, pre+" item_id", l.ItemID); err != nil {
		return Line{}, err
	}
	for name, v := range map[string]int64{"received_qty": l.ReceivedQty, "free_qty": l.FreeQty, "rejected_qty": l.RejectedQty} {
		if err := validate.Qty(ErrInvalid, pre+" "+name, v, 0); err != nil {
			return Line{}, err
		}
	}
	for name, v := range map[string]int64{"rate_paise": l.RatePaise, "mrp_paise": l.MRPPaise} {
		if err := validate.Rate(ErrInvalid, pre+" "+name, v); err != nil {
			return Line{}, err
		}
	}
	if l.ReceivedQty+l.FreeQty+l.RejectedQty == 0 {
		return Line{}, fmt.Errorf("%w: %s: nothing was received", ErrInvalid, pre)
	}
	if l.GSTRateBps < 0 || l.GSTRateBps > commercepolicy.MaxGSTRateBps || l.POLineNo < 0 {
		return Line{}, fmt.Errorf("%w: %s: gst_rate_bps or po_line_no out of range", ErrInvalid, pre)
	}
	desc, err := validate.Text(ErrInvalid, pre+" description", l.Description, 200, true)
	if err != nil {
		return Line{}, err
	}
	line := Line{LineNo: n, Kind: l.Kind, ItemID: l.ItemID, Description: desc, POLineNo: l.POLineNo, HSN: l.HSN,
		GSTRateBps: l.GSTRateBps, MRPPaise: l.MRPPaise, RatePaise: l.RatePaise, ReceivedQty: l.ReceivedQty,
		FreeQty: l.FreeQty, RejectedQty: l.RejectedQty}
	if l.Kind == LineProduct {
		return withBatchFacts(line, l, pre)
	}
	return line, nil
}

// withBatchFacts adds and checks what a medicine line must state about its batch.
func withBatchFacts(line Line, l LineInput, pre string) (Line, error) {
	bn, err := validate.Text(ErrInvalid, pre+" batch_number", l.BatchNumber, 100, false)
	if err != nil {
		return Line{}, err
	}
	if l.MfgDate.IsZero() || l.ExpiryDate.IsZero() {
		return Line{}, fmt.Errorf("%w: %s: mfg_date and expiry_date are required", ErrInvalid, pre)
	}
	if !expiry.IsMonthEnd(l.ExpiryDate) {
		return Line{}, fmt.Errorf("%w: %s: expiry_date must be the last day of the printed month", ErrInvalid, pre)
	}
	if !l.ExpiryDate.After(l.MfgDate) {
		return Line{}, fmt.Errorf("%w: %s: expiry_date must be after mfg_date", ErrInvalid, pre)
	}
	line.BatchNumber, line.MfgDate, line.ExpiryDate = bn, l.MfgDate.UTC(), l.ExpiryDate.UTC()
	return line, nil
}

// New constructs a goods receipt, not yet billed.
func New(in NewInput) (*GoodsReceipt, error) {
	if err := validate.UUID(ErrInvalid, "id", in.ID.String()); err != nil {
		return nil, err
	}
	if err := validate.UUID(ErrInvalid, "tenant_id", in.TenantID.String()); err != nil {
		return nil, err
	}
	if err := validate.UUID(ErrInvalid, "actor", in.Actor.String()); err != nil {
		return nil, err
	}
	if err := validate.UUID(ErrInvalid, "supplier_id", in.SupplierID); err != nil {
		return nil, err
	}
	if in.PurchaseOrderID != "" {
		if err := validate.UUID(ErrInvalid, "purchase_order_id", in.PurchaseOrderID); err != nil {
			return nil, err
		}
	}
	if in.NumberSeq <= 0 || in.ReceivedOn.IsZero() {
		return nil, fmt.Errorf("%w: number_seq and received_on are required", ErrInvalid)
	}
	ref, err := validate.Text(ErrInvalid, "supplier_ref", in.SupplierRef, 100, false)
	if err != nil {
		return nil, err
	}
	if RefKey(ref) == "" {
		return nil, fmt.Errorf("%w: supplier_ref needs a letter or a digit", ErrInvalid)
	}
	notes, err := validate.Text(ErrInvalid, "notes", in.Notes, 1000, true)
	if err != nil {
		return nil, err
	}
	lines, err := buildLines(in.Lines)
	if err != nil {
		return nil, err
	}
	billing := NothingToBill
	seen := map[string]bool{}
	for _, l := range lines {
		// against an order every line names its order line; without one, none does
		if (in.PurchaseOrderID != "") != (l.POLineNo > 0) {
			return nil, fmt.Errorf("%w: line %d: a receipt names order lines exactly when it is against an order", ErrInvalid, l.LineNo)
		}
		key := LineKey(in.PurchaseOrderID, l.POLineNo, l.Kind, l.ItemID, l.BatchNumber)
		if seen[key] {
			return nil, fmt.Errorf("%w: line %d: the same line twice on one receipt", ErrInvalid, l.LineNo)
		}
		seen[key] = true
		if l.ReceivedQty > 0 {
			billing = Unbilled
		}
	}
	now := in.Now.UTC()
	g := &GoodsReceipt{id: in.ID, tenantID: in.TenantID, numberSeq: in.NumberSeq, supplierID: in.SupplierID,
		purchaseOrderID: in.PurchaseOrderID, supplierRef: ref, receivedOn: in.ReceivedOn.UTC(), billing: billing,
		notes: notes, lines: lines, createdAt: now, createdBy: in.Actor}
	g.recordEvent(ChangedEvent{ReceiptID: g.id, TenantID: g.tenantID, SupplierID: g.supplierID, Action: ActionPosted, At: now})
	return g, nil
}

// AttachBatch records the Inventory batch a medicine line's stock went into.
func (g *GoodsReceipt) AttachBatch(lineNo int, batchID string) {
	if lineNo >= 1 && lineNo <= len(g.lines) {
		g.lines[lineNo-1].BatchID = batchID
	}
}

// ApplyBilling takes quantities of lines into a bill. A bill takes at most what was received and not
// yet billed ([ErrOverBilled]); the receipt moves to part_billed or billed.
func (g *GoodsReceipt) ApplyBilling(qs []BillQty, now time.Time) error {
	next := append([]Line(nil), g.lines...)
	for _, q := range qs {
		if q.LineNo < 1 || q.LineNo > len(next) || q.Qty <= 0 {
			return fmt.Errorf("%w: bill line %d is not a received line, or its quantity is not positive", ErrInvalid, q.LineNo)
		}
		l := &next[q.LineNo-1]
		if l.BilledQty+q.Qty > l.ReceivedQty {
			return fmt.Errorf("%w: line %d: %d received, %d already billed, %d asked", ErrOverBilled, q.LineNo, l.ReceivedQty, l.BilledQty, q.Qty)
		}
		l.BilledQty += q.Qty
	}
	g.lines = next
	g.billing = Billed
	for _, l := range g.lines {
		if l.Unbilled() > 0 {
			g.billing = PartBilled
		}
	}
	g.version++
	g.recordEvent(ChangedEvent{ReceiptID: g.id, TenantID: g.tenantID, SupplierID: g.supplierID, Action: ActionBilled, At: now.UTC()})
	return nil
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID              ID
	TenantID        tenant.ID
	NumberSeq       int64
	SupplierID      string
	PurchaseOrderID string
	SupplierRef     string
	ReceivedOn      time.Time
	Billing         Billing
	Notes           string
	Lines           []Line
	Version         int64
	CreatedAt       time.Time
	CreatedBy       membership.ID
}

// UnmarshalFromDB rehydrates without validating or emitting events.
func UnmarshalFromDB(s Snapshot) *GoodsReceipt {
	return &GoodsReceipt{id: s.ID, tenantID: s.TenantID, numberSeq: s.NumberSeq, supplierID: s.SupplierID,
		purchaseOrderID: s.PurchaseOrderID, supplierRef: s.SupplierRef, receivedOn: s.ReceivedOn, billing: s.Billing,
		notes: s.Notes, lines: s.Lines, version: s.Version, createdAt: s.CreatedAt, createdBy: s.CreatedBy}
}

// ID returns the primary key.
func (g *GoodsReceipt) ID() ID { return g.id }

// TenantID returns the owning company.
func (g *GoodsReceipt) TenantID() tenant.ID { return g.tenantID }

// NumberSeq is the sequence value of the display number (GRN-0001).
func (g *GoodsReceipt) NumberSeq() int64 { return g.numberSeq }

// SupplierID returns the supplier the goods came from.
func (g *GoodsReceipt) SupplierID() string { return g.supplierID }

// PurchaseOrderID returns the order received against, or "".
func (g *GoodsReceipt) PurchaseOrderID() string { return g.purchaseOrderID }

// SupplierRef returns the supplier's challan or invoice number.
func (g *GoodsReceipt) SupplierRef() string { return g.supplierRef }

// LineKeys are the duplicate-guard keys of the delivered lines ([LineKey]), one per line.
func (g *GoodsReceipt) LineKeys() []string {
	out := make([]string, 0, len(g.lines))
	for _, l := range g.lines {
		out = append(out, LineKey(g.purchaseOrderID, l.POLineNo, l.Kind, l.ItemID, l.BatchNumber))
	}
	return out
}

// ReceivedOn returns the date the goods arrived.
func (g *GoodsReceipt) ReceivedOn() time.Time { return g.receivedOn }

// Billing returns how far bills have taken the receipt.
func (g *GoodsReceipt) Billing() Billing { return g.billing }

// Notes returns the free-text notes.
func (g *GoodsReceipt) Notes() string { return g.notes }

// Lines returns a copy of the lines.
func (g *GoodsReceipt) Lines() []Line { return append([]Line(nil), g.lines...) }

// Version is the optimistic-concurrency token.
func (g *GoodsReceipt) Version() int64 { return g.version }

// CreatedAt returns the creation instant.
func (g *GoodsReceipt) CreatedAt() time.Time { return g.createdAt }

// CreatedBy returns the member that booked the receipt.
func (g *GoodsReceipt) CreatedBy() membership.ID { return g.createdBy }

// PullEvents drains the recorded domain events.
func (g *GoodsReceipt) PullEvents() []Event {
	out := g.events
	g.events = nil
	return out
}

func (g *GoodsReceipt) recordEvent(e Event) { g.events = append(g.events, e) }
