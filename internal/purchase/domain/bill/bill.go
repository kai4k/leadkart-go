// Package bill owns the [Bill] aggregate (purchase bill, internal number PB-0001): the supplier's
// invoice for goods received, with the GST input it carries and what is still owed.
//
// Rules:
//   - A bill covers received lines of one supplier's receipts (the way Tally and Busy link many
//     receipt notes to one bill). The billed quantity of a line is at most what was received and not
//     yet billed; the handler enforces that under the receipt's row lock.
//   - The same supplier invoice cannot be entered twice in a fiscal year (unique key).
//   - A line whose rate differs from the order's by more than the tolerance holds the bill as
//     needs_review until a manager accepts the variance; a held bill takes no payment.
//   - The tax is CGST + SGST within the company's state and IGST between states. The split is
//     common/gsttax, injected through [Terms.Split]: the domain stays free of it, and the one function
//     serves the buy side and (when it adopts it) the sell side.
//   - The due date is the bill date plus the supplier's terms, capped at 45 days for a micro or small
//     supplier (MSMED Act s.15; Income Tax s.43B(h)).
//   - outstanding = total - paid - debited, never below zero; payments and debit notes lower it.
package bill

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/validate"
)

// Errors of the aggregate.
var (
	// ErrInvalid is the sentinel for constructor and mutator invariant violations (422).
	ErrInvalid = errors.New("bill: invalid")
	// ErrNeedsReview — the bill is held for a rate variance and takes no payment (409).
	ErrNeedsReview = errors.New("bill: held for review of a rate variance")
	// ErrExceedsOutstanding — a payment or debit larger than what is still owed (409).
	ErrExceedsOutstanding = errors.New("bill: more than the outstanding amount")
	// ErrNothingToAccept — the bill is not held (409).
	ErrNothingToAccept = errors.New("bill: no variance to accept")
)

// MaxLines bounds a document.
const MaxLines = 200

// MSMEDueCapDays is the longest credit a micro or small supplier may be given (MSMED Act s.15).
const MSMEDueCapDays = 45

// ID is the bill primary key (UUIDv7).
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// Review is whether the bill is held.
type Review string

// The two review states; they match the CHECK of purchase.bills.review.
const (
	ReviewOK          Review = "ok"
	ReviewNeedsReview Review = "needs_review"
)

// Line is one billed line, with its tax by head.
type Line struct {
	GRNID        string `json:"grn_id"`
	GRNLineNo    int    `json:"grn_line_no"`
	Kind         string `json:"kind"`
	ItemID       string `json:"item_id"`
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

// LineInput is what the caller states of a line; the handler stamps the rest from the receipt.
type LineInput struct {
	GRNID       string
	GRNLineNo   int
	Kind        string
	ItemID      string
	Description string
	HSN         string
	GSTRateBps  int
	Qty         int64
	RatePaise   int64
	// PORatePaise is the rate on the order line, 0 when the receipt had no order.
	PORatePaise int64
}

// Tax is the GST of a line or of a bill, by head.
type Tax struct {
	CGST int64
	SGST int64
	IGST int64
}

// Total is the sum of the three heads.
func (t Tax) Total() int64 { return t.CGST + t.SGST + t.IGST }

// Add returns the head-wise sum.
func (t Tax) Add(o Tax) Tax {
	return Tax{CGST: t.CGST + o.CGST, SGST: t.SGST + o.SGST, IGST: t.IGST + o.IGST}
}

// Terms are what the bill needs to know of the supplier and the company.
type Terms struct {
	SupplierState string
	CompanyState  string
	// Split computes the tax of one line (the taxable amount in paise at a rate in basis points) for
	// the two states above. Required.
	Split            func(taxablePaise int64, rateBps int) (Tax, error)
	PaymentTermsDays int
	MSMECapped       bool
	// RateToleranceBps is the variance against the order rate a bill accepts without review.
	RateToleranceBps int
}

// NewInput is the constructor input.
type NewInput struct {
	ID          ID
	TenantID    tenant.ID
	NumberSeq   int64
	Actor       membership.ID
	SupplierID  string
	InvoiceNo   string
	BillDate    time.Time
	ITCEligible bool
	Terms       Terms
	Lines       []LineInput
	Now         time.Time
}

// Bill is the aggregate root.
type Bill struct {
	id            ID
	tenantID      tenant.ID
	numberSeq     int64
	supplierID    string
	invoiceNo     string
	invoiceKey    string
	fiscalYear    string
	billDate      time.Time
	dueOn         time.Time
	review        Review
	itcEligible   bool
	supplierState string
	companyState  string
	lines         []Line
	tax           Tax
	taxable       int64
	paid          int64
	debited       int64
	outstanding   int64
	version       int64
	createdAt     time.Time
	updatedAt     time.Time
	createdBy     membership.ID
	events        []Event
}

// InvoiceKey normalises a supplier's invoice number for the duplicate guard: upper case, letters and
// digits only, so "inv/0042", "INV-0042" and "inv 0042" are one invoice.
func InvoiceKey(no string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(no) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// FiscalYear is the Indian financial year (April to March) of a date: 2026-27.
func FiscalYear(d time.Time) string {
	y := d.Year()
	if d.Month() < time.April {
		y--
	}
	return fmt.Sprintf("%d-%02d", y, (y+1)%100)
}

// DueOn is the date a bill must be paid by under the supplier's terms.
func DueOn(billDate time.Time, termsDays int, msmeCapped bool) time.Time {
	days := termsDays
	if msmeCapped && days > MSMEDueCapDays {
		days = MSMEDueCapDays
	}
	return billDate.AddDate(0, 0, days)
}

func buildLines(in []LineInput, t Terms) (lines []Line, tax Tax, taxable int64, held bool, err error) {
	if t.Split == nil {
		return nil, tax, 0, false, fmt.Errorf("%w: a tax splitter is required", ErrInvalid)
	}
	if len(in) == 0 || len(in) > MaxLines {
		return nil, tax, 0, false, fmt.Errorf("%w: between 1 and %d lines are required", ErrInvalid, MaxLines)
	}
	for i, l := range in {
		pre := fmt.Sprintf("line %d", i+1)
		if err := validate.UUID(ErrInvalid, pre+" grn_id", l.GRNID); err != nil {
			return nil, tax, 0, false, err
		}
		if err := validate.UUID(ErrInvalid, pre+" item_id", l.ItemID); err != nil {
			return nil, tax, 0, false, err
		}
		if err := validate.Positive(ErrInvalid, pre+" qty", l.Qty); err != nil {
			return nil, tax, 0, false, err
		}
		if err := validate.NonNegative(ErrInvalid, pre+" rate_paise", l.RatePaise); err != nil {
			return nil, tax, 0, false, err
		}
		if l.GRNLineNo < 1 {
			return nil, tax, 0, false, fmt.Errorf("%w: %s: grn_line_no required", ErrInvalid, pre)
		}
		base := l.Qty * l.RatePaise
		sp, gerr := t.Split(base, l.GSTRateBps)
		if gerr != nil {
			return nil, tax, 0, false, fmt.Errorf("%w: %s: %w", ErrInvalid, pre, gerr)
		}
		if varies(l.RatePaise, l.PORatePaise, t.RateToleranceBps) {
			held = true
		}
		tax = tax.Add(sp)
		taxable += base
		lines = append(lines, Line{GRNID: l.GRNID, GRNLineNo: l.GRNLineNo, Kind: l.Kind, ItemID: l.ItemID, Description: l.Description,
			HSN: l.HSN, GSTRateBps: l.GSTRateBps, Qty: l.Qty, RatePaise: l.RatePaise, TaxablePaise: base,
			CGSTPaise: sp.CGST, SGSTPaise: sp.SGST, IGSTPaise: sp.IGST})
	}
	return lines, tax, taxable, held, nil
}

// varies reports whether rate differs from the order rate by more than tolBps of the order rate.
func varies(rate, poRate int64, tolBps int) bool {
	if poRate <= 0 {
		return false
	}
	diff := rate - poRate
	if diff < 0 {
		diff = -diff
	}
	return diff*10000 > poRate*int64(tolBps)
}

// New constructs a bill. It is held for review when a rate varies from the order beyond the tolerance.
func New(in NewInput) (*Bill, error) {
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
	no, err := validate.Text(ErrInvalid, "invoice_no", in.InvoiceNo, 100, false)
	if err != nil {
		return nil, err
	}
	key := InvoiceKey(no)
	if key == "" || in.NumberSeq <= 0 || in.BillDate.IsZero() {
		return nil, fmt.Errorf("%w: invoice_no with a letter or digit, number_seq and bill_date are required", ErrInvalid)
	}
	if in.Terms.PaymentTermsDays < 0 || in.Terms.RateToleranceBps < 0 {
		return nil, fmt.Errorf("%w: terms must be >= 0", ErrInvalid)
	}
	lines, tax, taxable, held, err := buildLines(in.Lines, in.Terms)
	if err != nil {
		return nil, err
	}
	now := in.Now.UTC()
	total := taxable + tax.Total()
	review := ReviewOK
	if held {
		review = ReviewNeedsReview
	}
	b := &Bill{id: in.ID, tenantID: in.TenantID, numberSeq: in.NumberSeq, supplierID: in.SupplierID, invoiceNo: no, invoiceKey: key,
		fiscalYear: FiscalYear(in.BillDate), billDate: in.BillDate.UTC(),
		dueOn:  DueOn(in.BillDate.UTC(), in.Terms.PaymentTermsDays, in.Terms.MSMECapped),
		review: review, itcEligible: in.ITCEligible, supplierState: in.Terms.SupplierState, companyState: in.Terms.CompanyState,
		lines: lines, tax: tax, taxable: taxable, outstanding: total, createdAt: now, updatedAt: now, createdBy: in.Actor}
	b.recordEvent(ChangedEvent{BillID: b.id, TenantID: b.tenantID, SupplierID: b.supplierID, Action: ActionPosted, At: now})
	return b, nil
}

// AcceptVariance releases a bill held for a rate variance.
func (b *Bill) AcceptVariance(now time.Time) error {
	if b.review != ReviewNeedsReview {
		return ErrNothingToAccept
	}
	b.review = ReviewOK
	b.touch(now)
	b.recordEvent(ChangedEvent{BillID: b.id, TenantID: b.tenantID, SupplierID: b.supplierID, Action: ActionVarianceAccepted, At: b.updatedAt})
	return nil
}

// ApplyPayment takes amount off what is owed. A held bill takes none.
func (b *Bill) ApplyPayment(amount int64, now time.Time) error {
	if b.review == ReviewNeedsReview {
		return ErrNeedsReview
	}
	if err := b.take(amount); err != nil {
		return err
	}
	b.paid += amount
	b.touch(now)
	b.recordEvent(ChangedEvent{BillID: b.id, TenantID: b.tenantID, SupplierID: b.supplierID, Action: ActionPaid, At: b.updatedAt})
	return nil
}

// ApplyDebit takes the amount of a debit note off what is owed.
func (b *Bill) ApplyDebit(amount int64, now time.Time) error {
	if err := b.take(amount); err != nil {
		return err
	}
	b.debited += amount
	b.touch(now)
	b.recordEvent(ChangedEvent{BillID: b.id, TenantID: b.tenantID, SupplierID: b.supplierID, Action: ActionDebited, At: b.updatedAt})
	return nil
}

func (b *Bill) take(amount int64) error {
	if amount <= 0 {
		return fmt.Errorf("%w: amount must be > 0", ErrInvalid)
	}
	if amount > b.outstanding {
		return fmt.Errorf("%w: %d owed, %d asked", ErrExceedsOutstanding, b.outstanding, amount)
	}
	b.outstanding -= amount
	return nil
}

func (b *Bill) touch(now time.Time) {
	b.version++
	b.updatedAt = now.UTC()
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID            ID
	TenantID      tenant.ID
	NumberSeq     int64
	SupplierID    string
	InvoiceNo     string
	InvoiceKey    string
	FiscalYear    string
	BillDate      time.Time
	DueOn         time.Time
	Review        Review
	ITCEligible   bool
	SupplierState string
	CompanyState  string
	Lines         []Line
	Tax           Tax
	Taxable       int64
	Paid          int64
	Debited       int64
	Outstanding   int64
	Version       int64
	CreatedAt     time.Time
	UpdatedAt     time.Time
	CreatedBy     membership.ID
}

// UnmarshalFromDB rehydrates without validating or emitting events.
func UnmarshalFromDB(s Snapshot) *Bill {
	return &Bill{id: s.ID, tenantID: s.TenantID, numberSeq: s.NumberSeq, supplierID: s.SupplierID, invoiceNo: s.InvoiceNo,
		invoiceKey: s.InvoiceKey, fiscalYear: s.FiscalYear, billDate: s.BillDate, dueOn: s.DueOn, review: s.Review,
		itcEligible: s.ITCEligible, supplierState: s.SupplierState, companyState: s.CompanyState, lines: s.Lines, tax: s.Tax,
		taxable: s.Taxable, paid: s.Paid, debited: s.Debited, outstanding: s.Outstanding, version: s.Version,
		createdAt: s.CreatedAt, updatedAt: s.UpdatedAt, createdBy: s.CreatedBy}
}

// ID returns the primary key.
func (b *Bill) ID() ID { return b.id }

// TenantID returns the owning company.
func (b *Bill) TenantID() tenant.ID { return b.tenantID }

// NumberSeq is the sequence value of the display number (PB-0001).
func (b *Bill) NumberSeq() int64 { return b.numberSeq }

// SupplierID returns the supplier that billed.
func (b *Bill) SupplierID() string { return b.supplierID }

// InvoiceNo returns the supplier's invoice number as typed.
func (b *Bill) InvoiceNo() string { return b.invoiceNo }

// InvoiceKey returns the normalised invoice number the duplicate guard compares.
func (b *Bill) InvoiceKey() string { return b.invoiceKey }

// FiscalYear returns the financial year of the bill date.
func (b *Bill) FiscalYear() string { return b.fiscalYear }

// BillDate returns the invoice date.
func (b *Bill) BillDate() time.Time { return b.billDate }

// DueOn returns the date the bill falls due.
func (b *Bill) DueOn() time.Time { return b.dueOn }

// Review returns whether the bill is held.
func (b *Bill) Review() Review { return b.review }

// ITCEligible reports whether the GST on the bill is claimed as input credit.
func (b *Bill) ITCEligible() bool { return b.itcEligible }

// SupplierState returns the supplier's state code at billing.
func (b *Bill) SupplierState() string { return b.supplierState }

// CompanyState returns the company's state code at billing.
func (b *Bill) CompanyState() string { return b.companyState }

// Lines returns a copy of the lines.
func (b *Bill) Lines() []Line { return append([]Line(nil), b.lines...) }

// Tax returns the GST by head.
func (b *Bill) Tax() Tax { return b.tax }

// Taxable returns the amount before GST.
func (b *Bill) Taxable() int64 { return b.taxable }

// Total is the invoice value.
func (b *Bill) Total() int64 { return b.taxable + b.tax.Total() }

// Paid returns what payments have settled.
func (b *Bill) Paid() int64 { return b.paid }

// Debited returns what debit notes have taken off.
func (b *Bill) Debited() int64 { return b.debited }

// Outstanding returns what is still owed.
func (b *Bill) Outstanding() int64 { return b.outstanding }

// Version is the optimistic-concurrency token.
func (b *Bill) Version() int64 { return b.version }

// CreatedAt returns the creation instant.
func (b *Bill) CreatedAt() time.Time { return b.createdAt }

// UpdatedAt returns the last change.
func (b *Bill) UpdatedAt() time.Time { return b.updatedAt }

// CreatedBy returns the member that entered the bill.
func (b *Bill) CreatedBy() membership.ID { return b.createdBy }

// PullEvents drains the recorded domain events.
func (b *Bill) PullEvents() []Event {
	out := b.events
	b.events = nil
	return out
}

func (b *Bill) recordEvent(e Event) { b.events = append(b.events, e) }
