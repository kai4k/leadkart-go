// Package jobwork owns the [Challan] aggregate: a job-work challan (JW-0001) for packing material the
// company sends to its contract manufacturer (the job worker), and what comes back against it.
//
// Canon: Tally and MARG "material out / material in" job work, and CGST Act section 143 with the
// ITC-04 return (inputs sent to and received from a job worker, quarterly or annually). Inputs are
// to come back, or be supplied from the job worker's premises, within one year of the challan.
//
// A line is sent once; every receipt takes part of it back as returned material, or books it as
// consumed in the manufacture. The balance of a line is sent − returned − consumed and never goes
// below zero. When every line balances to zero the challan closes. Quantities of material stock
// follow in the handler (out on send, in on return), in the same transaction.
package jobwork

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
	ErrInvalid = errors.New("jobwork: invalid")
	// ErrClosed — the challan has no balance left to receive (409).
	ErrClosed = errors.New("jobwork: challan is closed")
	// ErrOverReceived — a receipt takes more than the balance of a line (409).
	ErrOverReceived = errors.New("jobwork: more received than the balance with the job worker")
)

// MaxLines bounds a document; MaxReceipts bounds the history one challan keeps.
const (
	MaxLines    = 100
	MaxReceipts = 200
)

// ReturnDueOn is the date inputs sent on sent are due back: one calendar year later (CGST Act s.143(1)).
func ReturnDueOn(sent time.Time) time.Time { return sent.AddDate(1, 0, 0) }

// LastSentDueBy is the latest challan date whose inputs are due back on or before on.
func LastSentDueBy(on time.Time) time.Time {
	sent := on.AddDate(-1, 0, 0)
	// from a 29 February the subtraction lands on 1 March, which is due a day after on
	if ReturnDueOn(sent).After(on) {
		return sent.AddDate(0, 0, -1)
	}
	return sent
}

// ReturnDueSoonDays is how far ahead job-work inputs due back are announced and listed as due soon.
const ReturnDueSoonDays = 30

// ID is the challan primary key (UUIDv7).
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// State is whether goods are still with the job worker.
type State string

// The states; they match the CHECK of purchase.jobwork_challans.state.
const (
	StateOpen      State = "open"
	StateClosed    State = "closed"
	StateCancelled State = "cancelled"
)

// GoodsType is the ITC-04 "type of goods" of a line: inputs or capital goods.
type GoodsType string

// The two types of goods of ITC-04 table 4. Packing material is an input; a mould or a die lent to the
// job worker is a capital good.
const (
	GoodsInputs       GoodsType = "inputs"
	GoodsCapitalGoods GoodsType = "capital_goods"
)

// Line is one material sent. The GST rate and the type of goods are stamped from the material master,
// so the ITC-04 return carries the rates of tax without re-keying.
type Line struct {
	LineNo      int       `json:"line_no"`
	MaterialID  string    `json:"material_id"`
	Description string    `json:"description"`
	HSN         string    `json:"hsn"`
	UQC         string    `json:"uqc"` // unit of quantity, as the material states it
	GSTRateBps  int       `json:"gst_rate_bps"`
	GoodsType   GoodsType `json:"goods_type"`
	QtySent     int64     `json:"qty_sent"`
	ValuePaise  int64     `json:"value_paise"`
	QtyReturned int64     `json:"qty_returned"`
	QtyConsumed int64     `json:"qty_consumed"`
	QtyLost     int64     `json:"qty_lost"`
}

// Balance is what is still with the job worker.
func (l Line) Balance() int64 { return l.QtySent - l.QtyReturned - l.QtyConsumed - l.QtyLost }

// LineInput is the editable part of a line.
type LineInput struct {
	MaterialID  string
	Description string
	HSN         string
	UQC         string
	GSTRateBps  int
	GoodsType   GoodsType
	QtySent     int64
	ValuePaise  int64
}

// ReceiptLine is the part of one challan line a receipt takes back, books as consumed in the job, or
// books as lost or wasted (ITC-04 table 5A "losses and wastes").
type ReceiptLine struct {
	LineNo      int   `json:"line_no"`
	QtyReturned int64 `json:"qty_returned"`
	QtyConsumed int64 `json:"qty_consumed"`
	QtyLost     int64 `json:"qty_lost"`
}

// Receipt is one receipt against the challan (material in, finished goods back).
type Receipt struct {
	ReceiptNo  int       `json:"receipt_no"`
	ReceivedOn time.Time `json:"received_on"`
	ChallanRef string    `json:"challan_ref"` // the job worker's own challan or invoice number
	// ChallanDate is the date of the job worker's challan (ITC-04 table 5A).
	ChallanDate time.Time `json:"challan_date"`
	// NatureOfJobWork is what the job worker did (ITC-04 table 5A), e.g. "packing", "labelling".
	NatureOfJobWork string        `json:"nature_of_job_work"`
	Lines           []ReceiptLine `json:"lines"`
	FGDescription   string        `json:"fg_description"`
	FGQty           int64         `json:"fg_qty"`
	GRNID           string        `json:"grn_id,omitempty"` // the goods receipt that took the finished goods in, if any
	RecordedAt      time.Time     `json:"recorded_at"`
	CancelledAt     *time.Time    `json:"cancelled_at,omitzero"` // set when the receipt is cancelled
	CancelReason    string        `json:"cancel_reason,omitempty"`
	CancelledBy     string        `json:"cancelled_by,omitempty"`
}

// ReceiptInput is the input of [Challan.ReceiveBack].
type ReceiptInput struct {
	ReceivedOn time.Time
	ChallanRef string
	// ChallanDate is the job worker's challan date; zero takes ReceivedOn.
	ChallanDate     time.Time
	NatureOfJobWork string
	Lines           []ReceiptLine
	FGDescription   string
	FGQty           int64
	GRNID           string
}

// NewInput is the constructor input.
type NewInput struct {
	ID          ID
	TenantID    tenancy.ID
	NumberSeq   int64
	Actor       memberid.ID
	JobWorkerID string
	ChallanDate time.Time
	Purpose     string
	Lines       []LineInput
	// Parties are the company and the job worker (Supplier).
	Parties company.Parties
	Now     time.Time
}

// Challan is the aggregate root.
type Challan struct {
	cancellation Cancellation
	parties      company.Parties
	id           ID
	tenantID     tenancy.ID
	numberSeq    int64
	jobWorkerID  string
	challanDate  time.Time
	purpose      string
	state        State
	lines        []Line
	receipts     []Receipt
	totalValue   int64
	version      int64
	createdAt    time.Time
	updatedAt    time.Time
	createdBy    memberid.ID
	events       []Event
}

// New constructs an open challan.
func New(in NewInput) (*Challan, error) {
	if err := fieldcheck.UUID(ErrInvalid, "id", in.ID.String()); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "tenant_id", in.TenantID.String()); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "actor", in.Actor.String()); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "job_worker_id", in.JobWorkerID); err != nil {
		return nil, err
	}
	if in.NumberSeq <= 0 || in.ChallanDate.IsZero() {
		return nil, fmt.Errorf("%w: number_seq and challan_date are required", ErrInvalid)
	}
	purpose, err := fieldcheck.Text(ErrInvalid, "purpose", in.Purpose, 500, true)
	if err != nil {
		return nil, err
	}
	lines, total, err := buildLines(in.Lines)
	if err != nil {
		return nil, err
	}
	now := in.Now.UTC()
	c := &Challan{parties: in.Parties, id: in.ID, tenantID: in.TenantID, numberSeq: in.NumberSeq, jobWorkerID: in.JobWorkerID,
		challanDate: in.ChallanDate.UTC(), purpose: purpose, state: StateOpen, lines: lines, totalValue: total,
		createdAt: now, updatedAt: now, createdBy: in.Actor}
	c.recordEvent(Sent{ChallanID: c.id, TenantID: c.tenantID, JobWorkerID: c.jobWorkerID, At: now})
	return c, nil
}

func buildLines(in []LineInput) ([]Line, int64, error) {
	if len(in) == 0 || len(in) > MaxLines {
		return nil, 0, fmt.Errorf("%w: between 1 and %d lines are required", ErrInvalid, MaxLines)
	}
	seen := map[string]bool{}
	var total int64
	out := make([]Line, 0, len(in))
	for i, l := range in {
		pre := fmt.Sprintf("line %d", i+1)
		if err := fieldcheck.UUID(ErrInvalid, pre+" material_id", l.MaterialID); err != nil {
			return nil, 0, err
		}
		if seen[l.MaterialID] {
			return nil, 0, fmt.Errorf("%w: %s: the material is on the challan twice", ErrInvalid, pre)
		}
		seen[l.MaterialID] = true
		if err := validate.Qty(ErrInvalid, pre+" qty_sent", l.QtySent, 1); err != nil {
			return nil, 0, err
		}
		if err := validate.NonNegative(ErrInvalid, pre+" value_paise", l.ValuePaise); err != nil {
			return nil, 0, err
		}
		goods := l.GoodsType
		if goods == "" {
			goods = GoodsInputs
		}
		if goods != GoodsInputs && goods != GoodsCapitalGoods {
			return nil, 0, fmt.Errorf("%w: %s: goods_type %q unknown", ErrInvalid, pre, goods)
		}
		if !commercepolicy.IsGSTSlab(l.GSTRateBps) {
			return nil, 0, fmt.Errorf("%w: %s: gst_rate_bps must be a GST slab %v", ErrInvalid, pre, commercepolicy.GSTSlabsBps())
		}
		desc, err := fieldcheck.Text(ErrInvalid, pre+" description", l.Description, 200, true)
		if err != nil {
			return nil, 0, err
		}
		uqc, err := fieldcheck.Text(ErrInvalid, pre+" uqc", l.UQC, 20, false)
		if err != nil {
			return nil, 0, err
		}
		total += l.ValuePaise
		out = append(out, Line{LineNo: i + 1, MaterialID: l.MaterialID, Description: desc, HSN: l.HSN, UQC: uqc,
			GSTRateBps: l.GSTRateBps, GoodsType: goods, QtySent: l.QtySent, ValuePaise: l.ValuePaise})
	}
	return out, total, nil
}

// ReceiveBack records a receipt: it takes returned and consumed quantities off the lines' balances.
func (c *Challan) ReceiveBack(in ReceiptInput, now time.Time) error {
	if c.state == StateCancelled {
		return ErrCancelled
	}
	if c.state == StateClosed {
		return ErrClosed
	}
	if len(c.receipts) >= MaxReceipts {
		return fmt.Errorf("%w: a challan keeps at most %d receipts", ErrInvalid, MaxReceipts)
	}
	ref, err := fieldcheck.Text(ErrInvalid, "challan_ref", in.ChallanRef, 100, true)
	if err != nil {
		return err
	}
	fg, err := fieldcheck.Text(ErrInvalid, "fg_description", in.FGDescription, 200, true)
	if err != nil {
		return err
	}
	nature, err := fieldcheck.Text(ErrInvalid, "nature_of_job_work", in.NatureOfJobWork, 200, true)
	if err != nil {
		return err
	}
	if in.GRNID != "" {
		if err := fieldcheck.UUID(ErrInvalid, "grn_id", in.GRNID); err != nil {
			return err
		}
	}
	if in.ReceivedOn.IsZero() || len(in.Lines) == 0 || in.FGQty < 0 {
		return fmt.Errorf("%w: received_on, at least one line and a non-negative fg_qty are required", ErrInvalid)
	}
	jwDate := in.ChallanDate
	if jwDate.IsZero() {
		jwDate = in.ReceivedOn
	}
	if jwDate.Before(c.challanDate) {
		return fmt.Errorf("%w: the job worker's challan is dated before the challan it answers", ErrInvalid)
	}
	next, err := applyReceiptLines(c.lines, in.Lines)
	if err != nil {
		return err
	}
	c.lines = next
	c.receipts = append(append([]Receipt(nil), c.receipts...), Receipt{ReceiptNo: len(c.receipts) + 1, ReceivedOn: in.ReceivedOn.UTC(),
		ChallanRef: ref, ChallanDate: jwDate.UTC(), NatureOfJobWork: nature, Lines: append([]ReceiptLine(nil), in.Lines...),
		FGDescription: fg, FGQty: in.FGQty, GRNID: in.GRNID, RecordedAt: now.UTC()})
	c.state = StateClosed
	for _, l := range c.lines {
		if l.Balance() > 0 {
			c.state = StateOpen
		}
	}
	c.version++
	c.updatedAt = now.UTC()
	c.recordEvent(Received{ChallanID: c.id, TenantID: c.tenantID, JobWorkerID: c.jobWorkerID, At: c.updatedAt})
	return nil
}

// applyReceiptLines returns a copy of lines with a receipt's returned, consumed and lost quantities
// taken off their balances; a line that is not the challan's, carries no positive quantity or would
// go below zero refuses the whole receipt.
func applyReceiptLines(lines []Line, receipt []ReceiptLine) ([]Line, error) {
	next := append([]Line(nil), lines...)
	for _, r := range receipt {
		if r.LineNo < 1 || r.LineNo > len(next) || r.QtyReturned < 0 || r.QtyConsumed < 0 || r.QtyLost < 0 || r.QtyReturned+r.QtyConsumed+r.QtyLost == 0 {
			return nil, fmt.Errorf("%w: receipt line %d is not a challan line, or has no positive quantity", ErrInvalid, r.LineNo)
		}
		l := &next[r.LineNo-1]
		l.QtyReturned += r.QtyReturned
		l.QtyConsumed += r.QtyConsumed
		l.QtyLost += r.QtyLost
		if l.Balance() < 0 {
			return nil, fmt.Errorf("%w: line %d", ErrOverReceived, r.LineNo)
		}
	}
	return next, nil
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID           ID
	TenantID     tenancy.ID
	NumberSeq    int64
	JobWorkerID  string
	ChallanDate  time.Time
	Purpose      string
	State        State
	Lines        []Line
	Receipts     []Receipt
	TotalValue   int64
	Version      int64
	CreatedAt    time.Time
	UpdatedAt    time.Time
	CreatedBy    memberid.ID
	Parties      company.Parties
	Cancellation Cancellation
}

// UnmarshalFromDB rehydrates without validating or emitting events.
func UnmarshalFromDB(s Snapshot) *Challan {
	return &Challan{cancellation: s.Cancellation, parties: s.Parties, id: s.ID, tenantID: s.TenantID, numberSeq: s.NumberSeq, jobWorkerID: s.JobWorkerID, challanDate: s.ChallanDate,
		purpose: s.Purpose, state: s.State, lines: s.Lines, receipts: s.Receipts, totalValue: s.TotalValue, version: s.Version,
		createdAt: s.CreatedAt, updatedAt: s.UpdatedAt, createdBy: s.CreatedBy}
}

// Parties are the company and job worker the challan was issued with.
func (c *Challan) Parties() company.Parties { return c.parties }

// ID returns the primary key.
func (c *Challan) ID() ID { return c.id }

// TenantID returns the owning company.
func (c *Challan) TenantID() tenancy.ID { return c.tenantID }

// NumberSeq is the sequence value of the display number (JW-0001).
func (c *Challan) NumberSeq() int64 { return c.numberSeq }

// JobWorkerID returns the supplier the material was sent to.
func (c *Challan) JobWorkerID() string { return c.jobWorkerID }

// ChallanDate returns the date the material left.
func (c *Challan) ChallanDate() time.Time { return c.challanDate }

// ReturnDueOn is the date the inputs are due back (CGST Act s.143).
func (c *Challan) ReturnDueOn() time.Time { return ReturnDueOn(c.challanDate) }

// Purpose returns the free-text purpose.
func (c *Challan) Purpose() string { return c.purpose }

// State returns open or closed.
func (c *Challan) State() State { return c.state }

// Lines returns a copy of the lines.
func (c *Challan) Lines() []Line { return append([]Line(nil), c.lines...) }

// Receipts returns a copy of the receipts.
func (c *Challan) Receipts() []Receipt { return append([]Receipt{}, c.receipts...) }

// TotalValue is the declared value sent.
func (c *Challan) TotalValue() int64 { return c.totalValue }

// Version is the optimistic-concurrency token.
func (c *Challan) Version() int64 { return c.version }

// CreatedAt returns the creation instant.
func (c *Challan) CreatedAt() time.Time { return c.createdAt }

// UpdatedAt returns the last change.
func (c *Challan) UpdatedAt() time.Time { return c.updatedAt }

// CreatedBy returns the member that issued the challan.
func (c *Challan) CreatedBy() memberid.ID { return c.createdBy }

// PullEvents drains the recorded domain events.
func (c *Challan) PullEvents() []Event {
	out := c.events
	c.events = nil
	return out
}

func (c *Challan) recordEvent(e Event) { c.events = append(c.events, e) }
