// Package purchaseorder owns the [PurchaseOrder] aggregate: what the company asks a supplier to
// send. Lines are medicines (a product of the Inventory catalogue) or packing material.
//
// States: draft → placed → part_received → received; short_closed (the rest will not come) and
// cancelled (before any receipt). There is no approval step (owner decision 2026-11-30): placing a
// PO needs only its permission. A goods receipt moves the received quantities through
// [PurchaseOrder.ApplyReceipt] under the order's row lock, which is the over-receipt guard.
package purchaseorder

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/validate"
)

// Errors of the aggregate.
var (
	// ErrInvalid is the sentinel for constructor and mutator invariant violations (422).
	ErrInvalid = errors.New("purchaseorder: invalid")
	// ErrInvalidTransition — an illegal state edge (409).
	ErrInvalidTransition = errors.New("purchaseorder: invalid state transition")
	// ErrChanged — the order was edited after the caller read it (409 order_changed).
	ErrChanged = errors.New("purchaseorder: changed since it was read")
	// ErrNotReceivable — the order takes no goods in its state (409 po_not_receivable).
	ErrNotReceivable = errors.New("purchaseorder: not receivable")
	// ErrOverReceipt — the receipt would take in more than ordered plus the allowed excess (409).
	ErrOverReceipt = errors.New("purchaseorder: over-receipt")
)

// MaxLines bounds a document (a PO of more lines is two POs).
const MaxLines = 200

// ID is the purchase order primary key (UUIDv7).
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// State is the lifecycle position.
type State string

// The closed set of states; they match the CHECK of purchase.purchase_orders.state.
const (
	StateDraft        State = "draft"
	StatePlaced       State = "placed"
	StatePartReceived State = "part_received"
	StateReceived     State = "received"
	StateShortClosed  State = "short_closed"
	StateCancelled    State = "cancelled"
)

// Receivable reports whether goods may be received against an order in this state.
func (s State) Receivable() bool { return s == StatePlaced || s == StatePartReceived }

// LineKind says what a line buys.
type LineKind string

// The two kinds of line.
const (
	LineProduct  LineKind = "product"
	LineMaterial LineKind = "material"
)

// Line is one ordered item. The GST rate and the HSN are stamped from the master when the line is
// written, so a later change of the master does not rewrite the order.
type Line struct {
	LineNo      int      `json:"line_no"`
	Kind        LineKind `json:"kind"`
	ItemID      string   `json:"item_id"`
	Description string   `json:"description"`
	HSN         string   `json:"hsn"`
	GSTRateBps  int      `json:"gst_rate_bps"`
	OrderedQty  int64    `json:"ordered_qty"`
	FreeQty     int64    `json:"free_qty"`
	RatePaise   int64    `json:"rate_paise"`
	// TaxPaise is the GST of the ordered quantity, worked out by the app layer with common/gsttax (one
	// head at the full rate: an order's place of supply is fixed by the bill, not here).
	TaxPaise        int64 `json:"tax_paise"`
	ReceivedQty     int64 `json:"received_qty"`
	ReceivedFreeQty int64 `json:"received_free_qty"`
}

// Taxable is the price of the ordered quantity before GST.
func (l Line) Taxable() int64 { return l.OrderedQty * l.RatePaise }

// Total is the price of the ordered quantity with GST.
func (l Line) Total() int64 { return l.Taxable() + l.TaxPaise }

// LineInput is the editable part of a line.
type LineInput struct {
	Kind        LineKind
	ItemID      string
	Description string
	HSN         string
	GSTRateBps  int
	OrderedQty  int64
	FreeQty     int64
	RatePaise   int64
	// TaxPaise is the GST of the line (common/gsttax.Tax), at most the taxable value at the highest slab (40%).
	TaxPaise int64
}

// maxTaxOf bounds the tax of a taxable value: the highest slab (40%) of it, rounded up.
func maxTaxOf(taxable int64) int64 { return (taxable*commercepolicy.MaxGSTRateBps + 9999) / 10000 }

// LineReceipt is the quantity one goods-receipt line takes in against a PO line.
type LineReceipt struct {
	LineNo int
	Qty    int64
	Free   int64
}

// Details are the editable facts of a draft.
type Details struct {
	SupplierID string
	ExpectedOn *time.Time
	Notes      string
	Lines      []LineInput
}

// NewInput is the constructor input.
type NewInput struct {
	ID        ID
	TenantID  tenancy.ID
	NumberSeq int64
	Actor     memberid.ID
	Details   Details
	Now       time.Time
}

// PurchaseOrder is the aggregate root.
type PurchaseOrder struct {
	id         ID
	tenantID   tenancy.ID
	numberSeq  int64
	supplierID string
	state      State
	expectedOn *time.Time
	notes      string
	reason     string
	lines      []Line
	version    int64
	createdAt  time.Time
	updatedAt  time.Time
	createdBy  memberid.ID
	// parties is nil while the order is a draft.
	parties *company.Parties
	events  []Event
}

// buildLines validates the inputs and numbers the lines.
func buildLines(in []LineInput) ([]Line, error) {
	if len(in) == 0 {
		return nil, fmt.Errorf("%w: at least one line is required", ErrInvalid)
	}
	if len(in) > MaxLines {
		return nil, fmt.Errorf("%w: at most %d lines", ErrInvalid, MaxLines)
	}
	out := make([]Line, 0, len(in))
	for i, l := range in {
		if l.Kind != LineProduct && l.Kind != LineMaterial {
			return nil, fmt.Errorf("%w: line %d: kind %q unknown", ErrInvalid, i+1, l.Kind)
		}
		if err := fieldcheck.UUID(ErrInvalid, fmt.Sprintf("line %d item_id", i+1), l.ItemID); err != nil {
			return nil, err
		}
		if err := validate.Qty(ErrInvalid, fmt.Sprintf("line %d ordered_qty", i+1), l.OrderedQty, 1); err != nil {
			return nil, err
		}
		if err := validate.Qty(ErrInvalid, fmt.Sprintf("line %d free_qty", i+1), l.FreeQty, 0); err != nil {
			return nil, err
		}
		if err := validate.PaidRate(ErrInvalid, fmt.Sprintf("line %d rate_paise", i+1), l.RatePaise); err != nil {
			return nil, err
		}
		if !commercepolicy.IsGSTSlab(l.GSTRateBps) {
			return nil, fmt.Errorf("%w: line %d: gst_rate_bps must be a GST slab %v", ErrInvalid, i+1, commercepolicy.GSTSlabsBps())
		}
		desc, err := fieldcheck.Text(ErrInvalid, "description", l.Description, 200, true)
		if err != nil {
			return nil, err
		}
		if l.TaxPaise < 0 || l.TaxPaise > maxTaxOf(l.OrderedQty*l.RatePaise) {
			return nil, fmt.Errorf("%w: line %d: tax_paise out of range", ErrInvalid, i+1)
		}
		out = append(out, Line{LineNo: i + 1, Kind: l.Kind, ItemID: l.ItemID, Description: desc, HSN: l.HSN,
			GSTRateBps: l.GSTRateBps, OrderedQty: l.OrderedQty, FreeQty: l.FreeQty, RatePaise: l.RatePaise, TaxPaise: l.TaxPaise})
	}
	return out, nil
}

func checkHeader(d Details) (string, error) {
	if err := fieldcheck.UUID(ErrInvalid, "supplier_id", d.SupplierID); err != nil {
		return "", err
	}
	return fieldcheck.Text(ErrInvalid, "notes", d.Notes, 1000, true)
}

// New constructs a draft purchase order.
func New(in NewInput) (*PurchaseOrder, error) {
	if err := fieldcheck.UUID(ErrInvalid, "id", in.ID.String()); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "tenant_id", in.TenantID.String()); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "actor", in.Actor.String()); err != nil {
		return nil, err
	}
	if in.NumberSeq <= 0 {
		return nil, fmt.Errorf("%w: number_seq required", ErrInvalid)
	}
	notes, err := checkHeader(in.Details)
	if err != nil {
		return nil, err
	}
	lines, err := buildLines(in.Details.Lines)
	if err != nil {
		return nil, err
	}
	now := in.Now.UTC()
	po := &PurchaseOrder{id: in.ID, tenantID: in.TenantID, numberSeq: in.NumberSeq, supplierID: in.Details.SupplierID,
		state: StateDraft, expectedOn: in.Details.ExpectedOn, notes: notes, lines: lines,
		createdAt: now, updatedAt: now, createdBy: in.Actor}
	po.recordEvent(Drafted{OrderID: po.id, TenantID: po.tenantID, SupplierID: po.supplierID, At: now})
	return po, nil
}

// ExpectVersion refuses a change typed over an older copy of the order.
func (po *PurchaseOrder) ExpectVersion(v int64) error {
	if v != po.version {
		return fmt.Errorf("%w: version %d, expected %d", ErrChanged, po.version, v)
	}
	return nil
}

// Edit replaces the header and lines of a draft. A placed order is a commitment to the supplier and
// is not edited; cancel it and raise another.
func (po *PurchaseOrder) Edit(d Details, now time.Time) error {
	if po.state != StateDraft {
		return fmt.Errorf("%w: only a draft is edited (state %s)", ErrInvalidTransition, po.state)
	}
	notes, err := checkHeader(d)
	if err != nil {
		return err
	}
	lines, err := buildLines(d.Lines)
	if err != nil {
		return err
	}
	po.supplierID, po.expectedOn, po.notes, po.lines = d.SupplierID, d.ExpectedOn, notes, lines
	po.touch(now)
	po.recordEvent(Edited{OrderID: po.id, TenantID: po.tenantID, SupplierID: po.supplierID, At: po.updatedAt})
	return nil
}

// Place sends the order: draft → placed. p is what the order prints from now on.
func (po *PurchaseOrder) Place(p company.Parties, now time.Time) error {
	if po.state != StateDraft {
		return fmt.Errorf("%w: %s → placed", ErrInvalidTransition, po.state)
	}
	po.state, po.parties = StatePlaced, &p
	po.touch(now)
	po.recordEvent(Placed{OrderID: po.id, TenantID: po.tenantID, SupplierID: po.supplierID, At: po.updatedAt})
	return nil
}

// Cancel withdraws the order before any receipt. A draft cancelled takes p; a placed order keeps its own.
func (po *PurchaseOrder) Cancel(reason string, p company.Parties, now time.Time) error {
	r, err := fieldcheck.Text(ErrInvalid, "reason", reason, 500, false)
	if err != nil {
		return err
	}
	if po.state != StateDraft && po.state != StatePlaced {
		return fmt.Errorf("%w: %s → cancelled (a receipt was taken, short-close instead)", ErrInvalidTransition, po.state)
	}
	if po.state == StateDraft {
		po.parties = &p
	}
	po.state, po.reason = StateCancelled, r
	po.touch(now)
	po.recordEvent(Cancelled{OrderID: po.id, TenantID: po.tenantID, SupplierID: po.supplierID, At: po.updatedAt})
	return nil
}

// ShortClose ends an order that will not be filled in full.
func (po *PurchaseOrder) ShortClose(reason string, now time.Time) error {
	r, err := fieldcheck.Text(ErrInvalid, "reason", reason, 500, false)
	if err != nil {
		return err
	}
	if po.state != StatePlaced && po.state != StatePartReceived {
		return fmt.Errorf("%w: %s → short_closed", ErrInvalidTransition, po.state)
	}
	po.state, po.reason = StateShortClosed, r
	po.touch(now)
	po.recordEvent(ShortClosed{OrderID: po.id, TenantID: po.tenantID, SupplierID: po.supplierID, At: po.updatedAt})
	return nil
}

// ApplyReceipt takes a goods receipt's accepted and free quantities onto the lines. overBps is the
// excess over the ordered quantity a company tolerates (0 = none). It moves the state to part_received
// or received.
func (po *PurchaseOrder) ApplyReceipt(rs []LineReceipt, overBps int, now time.Time) error {
	if !po.state.Receivable() {
		return fmt.Errorf("%w: order is %s", ErrNotReceivable, po.state)
	}
	if len(rs) == 0 {
		return fmt.Errorf("%w: the receipt has no lines", ErrInvalid)
	}
	next := append([]Line(nil), po.lines...)
	for _, r := range rs {
		if r.LineNo < 1 || r.LineNo > len(next) {
			return fmt.Errorf("%w: line %d is not on the order", ErrInvalid, r.LineNo)
		}
		if r.Qty < 0 || r.Free < 0 {
			return fmt.Errorf("%w: line %d: quantities must be >= 0", ErrInvalid, r.LineNo)
		}
		l := &next[r.LineNo-1]
		l.ReceivedQty += r.Qty
		l.ReceivedFreeQty += r.Free
		// paid and scheme units are capped apart: free units never come in as paid ones (a bill takes the
		// accepted quantity at the rate), and paid units never hide in the scheme
		if l.ReceivedQty > withExcess(l.OrderedQty, overBps) {
			return fmt.Errorf("%w: line %d: %d received of %d ordered", ErrOverReceipt, r.LineNo, l.ReceivedQty, l.OrderedQty)
		}
		if l.ReceivedFreeQty > withExcess(l.FreeQty, overBps) {
			return fmt.Errorf("%w: line %d: %d free received of %d free ordered", ErrOverReceipt, r.LineNo, l.ReceivedFreeQty, l.FreeQty)
		}
	}
	po.lines = next
	po.state = StatePartReceived
	if po.fullyReceived() {
		po.state = StateReceived
	}
	po.touch(now)
	po.recordEvent(Received{OrderID: po.id, TenantID: po.tenantID, SupplierID: po.supplierID, At: po.updatedAt})
	return nil
}

// ReverseReceipt takes the quantities of a goods receipt that failed off the lines again: the compensation of the
// over-receipt lock [PurchaseOrder.ApplyReceipt] took when the receipt was posted. It never refuses: a line
// that is not on the order is skipped, a quantity larger than the line holds floors at zero. Unless the order was
// closed meanwhile (short-closed, cancelled: the person's decision stands) the state is recomputed from the
// quantities left. receiptID names the receipt that failed, for the event.
func (po *PurchaseOrder) ReverseReceipt(receiptID string, rs []LineReceipt, now time.Time) error {
	next := append([]Line(nil), po.lines...)
	for _, r := range rs {
		if r.LineNo < 1 || r.LineNo > len(next) {
			continue
		}
		l := &next[r.LineNo-1]
		l.ReceivedQty = max(0, l.ReceivedQty-r.Qty)
		l.ReceivedFreeQty = max(0, l.ReceivedFreeQty-r.Free)
	}
	po.lines = next
	if po.state.Receivable() || po.state == StateReceived {
		po.state = StatePlaced
		if po.anyReceived() {
			po.state = StatePartReceived
		}
		if po.fullyReceived() {
			po.state = StateReceived
		}
	}
	po.touch(now)
	po.recordEvent(ReceiptReversed{OrderID: po.id, ReceiptID: receiptID, TenantID: po.tenantID, SupplierID: po.supplierID, At: po.updatedAt})
	return nil
}

func (po *PurchaseOrder) anyReceived() bool {
	for _, l := range po.lines {
		if l.ReceivedQty > 0 || l.ReceivedFreeQty > 0 {
			return true
		}
	}
	return false
}

func withExcess(qty int64, overBps int) int64 { return qty + qty*int64(overBps)/10000 }

func (po *PurchaseOrder) fullyReceived() bool {
	for _, l := range po.lines {
		if l.ReceivedQty < l.OrderedQty {
			return false
		}
	}
	return true
}

func (po *PurchaseOrder) touch(now time.Time) {
	po.version++
	po.updatedAt = now.UTC()
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID         ID
	TenantID   tenancy.ID
	NumberSeq  int64
	SupplierID string
	State      State
	ExpectedOn *time.Time
	Notes      string
	Reason     string
	Lines      []Line
	Version    int64
	CreatedAt  time.Time
	UpdatedAt  time.Time
	CreatedBy  memberid.ID
	Parties    *company.Parties
}

// UnmarshalFromDB rehydrates without validating or emitting events.
func UnmarshalFromDB(s Snapshot) *PurchaseOrder {
	return &PurchaseOrder{id: s.ID, tenantID: s.TenantID, numberSeq: s.NumberSeq, supplierID: s.SupplierID, state: s.State,
		expectedOn: s.ExpectedOn, notes: s.Notes, reason: s.Reason, lines: s.Lines, version: s.Version,
		createdAt: s.CreatedAt, updatedAt: s.UpdatedAt, createdBy: s.CreatedBy, parties: s.Parties}
}

// Parties are the company and supplier the order was issued with; nil for a draft.
func (po *PurchaseOrder) Parties() *company.Parties { return po.parties }

// ID returns the primary key.
func (po *PurchaseOrder) ID() ID { return po.id }

// TenantID returns the owning company.
func (po *PurchaseOrder) TenantID() tenancy.ID { return po.tenantID }

// NumberSeq is the sequence value of the display number (PO-0001).
func (po *PurchaseOrder) NumberSeq() int64 { return po.numberSeq }

// SupplierID returns the supplier ordered from.
func (po *PurchaseOrder) SupplierID() string { return po.supplierID }

// State returns the lifecycle position.
func (po *PurchaseOrder) State() State { return po.state }

// ExpectedOn returns the date the goods are expected, if any.
func (po *PurchaseOrder) ExpectedOn() *time.Time { return po.expectedOn }

// Notes returns the free-text notes.
func (po *PurchaseOrder) Notes() string { return po.notes }

// Reason returns the cancel or short-close reason.
func (po *PurchaseOrder) Reason() string { return po.reason }

// Lines returns a copy of the lines.
func (po *PurchaseOrder) Lines() []Line { return append([]Line(nil), po.lines...) }

// Line returns line n (1-based) and whether it exists.
func (po *PurchaseOrder) Line(n int) (Line, bool) {
	if n < 1 || n > len(po.lines) {
		return Line{}, false
	}
	return po.lines[n-1], true
}

// Total is the order value with GST.
func (po *PurchaseOrder) Total() int64 {
	var t int64
	for _, l := range po.lines {
		t += l.Total()
	}
	return t
}

// Version is the optimistic-concurrency token.
func (po *PurchaseOrder) Version() int64 { return po.version }

// CreatedAt returns the creation instant.
func (po *PurchaseOrder) CreatedAt() time.Time { return po.createdAt }

// UpdatedAt returns the last change.
func (po *PurchaseOrder) UpdatedAt() time.Time { return po.updatedAt }

// CreatedBy returns the member that raised the order.
func (po *PurchaseOrder) CreatedBy() memberid.ID { return po.createdBy }

// PullEvents drains the recorded domain events.
func (po *PurchaseOrder) PullEvents() []Event {
	out := po.events
	po.events = nil
	return out
}

func (po *PurchaseOrder) recordEvent(e Event) { po.events = append(po.events, e) }
