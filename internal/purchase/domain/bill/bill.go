// Package bill owns the [Bill] aggregate (purchase bill, internal number PB-0001): the supplier's
// invoice for goods received, with the GST input it carries and what is still owed.
//
// Rules:
//   - A bill covers received lines of one supplier's receipts (the way Tally and Busy link many
//     receipt notes to one bill). The billed quantity of a line is at most what was received and not
//     yet billed; the handler enforces that under the receipt's row lock.
//   - The same supplier invoice cannot be entered twice in a fiscal year (unique key).
//   - A line whose rate differs from its reference rate (the order's rate, or the receipt's rate for a
//     receipt without an order) by more than the tolerance holds the bill as needs_review. A held bill
//     takes no payment. Maker-checker: the person who entered the bill can never release it
//     ([ErrOwnBill]); the release needs its own permission, decided at the route.
//   - The tax is CGST + SGST within the company's state and IGST between states, each head worked out
//     on its own. The rule is common/gsttax, injected through [Terms.TaxOf] (the domain stays free of
//     it; the one function serves the buy and the sell side). A supplier without a GSTIN charges no
//     GST, so its bill carries no tax heads and no input credit (reverse charge is out of scope: the
//     bill is entered at its value).
//   - The supplier's invoice total is entered with the bill. The computed total (taxable plus the
//     heads) must agree with it within the company's tolerance ([Terms.InvoiceTotalTolerancePaise], one
//     rupee by default); the difference is the bill's
//     round-off line and the bill owes exactly the invoice total ([ErrTotalMismatch] otherwise).
//   - The due date is the bill date plus the supplier's terms, capped at 45 days for a micro or small
//     supplier (MSMED Act s.15; Income Tax s.43B(h)).
//   - outstanding = total - paid - debited, never below zero (0 once cancelled, see [Bill.Cancel]); payments and debit notes lower it, and the
//     reversal of one ([Bill.ReversePayment], [Bill.ReverseDebit]) raises it again.
package bill

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/validate"
)

// Errors of the aggregate.
var (
	// ErrInvalid is the sentinel for constructor and mutator invariant violations (422).
	ErrInvalid = errors.New("bill: invalid")
	// ErrNeedsReview — the bill is held for review of a rate variance and takes no payment or debit note (409).
	ErrNeedsReview = errors.New("bill: held for review of a rate variance")
	// ErrExceedsOutstanding — a payment or debit larger than what is still owed (409).
	ErrExceedsOutstanding = errors.New("bill: more than the outstanding amount")
	// ErrNothingToAccept — the bill is not held (409).
	ErrNothingToAccept = errors.New("bill: no variance to accept")
	// ErrOwnBill — maker-checker: the person who entered a bill cannot release it (403).
	ErrOwnBill = errors.New("bill: the person who entered the bill cannot release it")
	// ErrTotalMismatch — the supplier's invoice total and the computed total differ by more than the
	// round-off allows (422); the error is a [*TotalMismatchError] carrying both numbers.
	ErrTotalMismatch = errors.New("bill: the invoice total does not match the lines")
)

// TotalMismatchError carries the two totals of a refused bill and the company's tolerance.
type TotalMismatchError struct {
	InvoiceTotalPaise  int64
	ComputedTotalPaise int64
	TolerancePaise     int64
	Parts              ComputedParts
}

func (e *TotalMismatchError) Error() string {
	return fmt.Sprintf("%s: the supplier's invoice says %d paise, the lines and their tax come to %d paise (at most %d apart)",
		ErrTotalMismatch, e.InvoiceTotalPaise, e.ComputedTotalPaise, e.TolerancePaise)
}

// Is matches [ErrTotalMismatch].
func (e *TotalMismatchError) Is(target error) bool { return target == ErrTotalMismatch }

// MaxLines bounds a document.
const MaxLines = 200

// MSMEDueCapDays is the longest credit a micro or small supplier may be given (MSMED Act s.15).
const MSMEDueCapDays = 45

// MaxRoundOffPaise bounds how far the supplier's invoice total may be from the computed total: the
// company chooses its own tolerance (purchase.invoice_total_tolerance_paise, default one rupee, the
// round-off of an invoice printed to the rupee) up to ₹100 each way (the column's CHECK).
const MaxRoundOffPaise = validate.MaxRoundOffPaise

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
	GRNID       string `json:"grn_id"`
	GRNLineNo   int    `json:"grn_line_no"`
	Kind        string `json:"kind"`
	ItemID      string `json:"item_id"`
	Description string `json:"description"`
	HSN         string `json:"hsn"`
	GSTRateBps  int    `json:"gst_rate_bps"`
	Qty         int64  `json:"qty"`
	RatePaise   int64  `json:"rate_paise"`
	// GrossPaise is qty × rate before the three discounts; TaxablePaise is after them.
	GrossPaise          int64 `json:"gross_paise"`
	TradeDiscountBps    int   `json:"trade_discount_bps"`
	SchemeDiscountPaise int64 `json:"scheme_discount_paise"`
	CashDiscountBps     int   `json:"cash_discount_bps"`
	DiscountPaise       int64 `json:"discount_paise"`
	TaxablePaise        int64 `json:"taxable_paise"`
	CGSTPaise           int64 `json:"cgst_paise"`
	SGSTPaise           int64 `json:"sgst_paise"`
	IGSTPaise           int64 `json:"igst_paise"`
	// ReferenceRatePaise is [LineInput.ReferenceRatePaise], kept so an edit judges the rate against it again.
	ReferenceRatePaise int64 `json:"reference_rate_paise"`
}

// LineInput is what the caller states of a line; the handler stamps the rest from the receipt.
type LineInput struct {
	GRNID               string
	GRNLineNo           int
	Kind                string
	ItemID              string
	Description         string
	HSN                 string
	GSTRateBps          int
	Qty                 int64
	RatePaise           int64
	TradeDiscountBps    int
	SchemeDiscountPaise int64
	CashDiscountBps     int
	// ReferenceRatePaise is the rate the billed rate is compared with: the order line's rate, or the
	// receipt line's rate when the receipt had no order.
	ReferenceRatePaise int64
}

// Tax is the GST of a line or of a bill, by head.
type Tax struct {
	CGST int64 `json:"cgst_paise"`
	SGST int64 `json:"sgst_paise"`
	IGST int64 `json:"igst_paise"`
}

// Total is the sum of the three heads.
func (t Tax) Total() int64 { return t.CGST + t.SGST + t.IGST }

func (t Tax) add(o Tax) Tax {
	return Tax{CGST: t.CGST + o.CGST, SGST: t.SGST + o.SGST, IGST: t.IGST + o.IGST}
}

// Terms are what the bill needs to know of the supplier and the company.
type Terms struct {
	SupplierState string
	CompanyState  string
	// SupplierRegistered is false for a supplier without a GSTIN: it charges no GST, so the bill
	// carries no tax heads and no input credit.
	SupplierRegistered bool
	// TaxOf is the tax of one line (taxable paise at a rate in basis points) between the two states:
	// common/gsttax, injected by the app layer. Required for a registered supplier.
	TaxOf            func(taxablePaise int64, rateBps int) (Tax, error)
	PaymentTermsDays int
	MSMECapped       bool
	// RateToleranceBps is the variance against the reference rate a bill accepts without review.
	RateToleranceBps int
	// InvoiceTotalTolerancePaise is how far the supplier's invoice total may be from the lines and
	// their tax (the company's purchase.invoice_total_tolerance_paise), at most [MaxRoundOffPaise].
	InvoiceTotalTolerancePaise int64
}

// NewInput is the constructor input.
type NewInput struct {
	ID          ID
	TenantID    tenancy.ID
	NumberSeq   int64
	Actor       memberid.ID
	SupplierID  string
	InvoiceNo   string
	BillDate    time.Time
	ITCEligible bool
	// InvoiceTotalPaise is the total printed on the supplier's invoice.
	InvoiceTotalPaise int64
	Terms             Terms
	Lines             []LineInput
	Charges           []ChargeInput
	// TCSPaise is the tax the supplier collected at source on this invoice.
	TCSPaise int64
	// Supplier is the supplier as the bill was entered.
	Supplier company.Supplier
	Now      time.Time
}

// Bill is the aggregate root.
type Bill struct {
	supplier           company.Supplier
	id                 ID
	tenantID           tenancy.ID
	numberSeq          int64
	supplierID         string
	invoiceNo          string
	invoiceKey         string
	fiscalYear         string
	billDate           time.Time
	dueOn              time.Time
	review             Review
	itcEligible        bool
	supplierState      string
	companyState       string
	lines              []Line
	tax                Tax
	taxable            int64
	roundOff           int64
	charges            []Charge
	discount           int64
	chargesTaxable     int64
	chargesExempt      int64
	tcs                int64
	paid               int64
	debited            int64
	outstanding        int64
	varianceAcceptedBy memberid.ID
	varianceAcceptedAt time.Time
	version            int64
	createdAt          time.Time
	updatedAt          time.Time
	createdBy          memberid.ID
	revisedBy          []memberid.ID
	status             Status
	cancellation       Cancellation
	events             []Event
}

// InvoiceKey normalises a supplier's invoice number for the duplicate guard ([validate.DocKey]: upper
// case, letters and digits only, so "inv/0042", "INV-0042" and "inv 0042" are one invoice).
func InvoiceKey(no string) string { return validate.DocKey(no) }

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
	return billDate.AddDate(0, 0, TermsDays(termsDays, msmeCapped))
}

// TermsDays is the days a bill of a supplier on termsDays is due after: its terms, at most
// [MSMEDueCapDays] for a micro or small supplier.
func TermsDays(termsDays int, msmeCapped bool) int {
	if msmeCapped && termsDays > MSMEDueCapDays {
		return MSMEDueCapDays
	}
	return termsDays
}

func checkLine(pre string, l LineInput) error {
	if err := fieldcheck.UUID(ErrInvalid, pre+" grn_id", l.GRNID); err != nil {
		return err
	}
	if err := fieldcheck.UUID(ErrInvalid, pre+" item_id", l.ItemID); err != nil {
		return err
	}
	if err := validate.Qty(ErrInvalid, pre+" qty", l.Qty, 1); err != nil {
		return err
	}
	if err := validate.PaidRate(ErrInvalid, pre+" rate_paise", l.RatePaise); err != nil {
		return err
	}
	if l.GRNLineNo < 1 {
		return fmt.Errorf("%w: %s: grn_line_no required", ErrInvalid, pre)
	}
	return nil
}

func errLineCount() error {
	return fmt.Errorf("%w: between 1 and %d lines are required", ErrInvalid, MaxLines)
}

func buildLines(in []LineInput, t Terms) (lines []Line, tax Tax, taxable int64, held bool, err error) {
	if t.SupplierRegistered && t.TaxOf == nil {
		return nil, tax, 0, false, fmt.Errorf("%w: a tax rule is required", ErrInvalid)
	}
	if len(in) > MaxLines {
		return nil, tax, 0, false, errLineCount()
	}
	for i, l := range in {
		pre := fmt.Sprintf("line %d", i+1)
		if err := checkLine(pre, l); err != nil {
			return nil, tax, 0, false, err
		}
		gross, discount, base, derr := lineTaxable(l.Qty, l.RatePaise, l.TradeDiscountBps, l.SchemeDiscountPaise, l.CashDiscountBps)
		if derr != nil {
			return nil, tax, 0, false, fmt.Errorf("%s: %w", pre, derr)
		}
		var sp Tax
		if t.SupplierRegistered {
			var gerr error
			if sp, gerr = t.TaxOf(base, l.GSTRateBps); gerr != nil {
				return nil, tax, 0, false, fmt.Errorf("%w: %s: %w", ErrInvalid, pre, gerr)
			}
			if sp.CGST < 0 || sp.SGST < 0 || sp.IGST < 0 {
				return nil, tax, 0, false, fmt.Errorf("%w: %s: a negative tax head", ErrInvalid, pre)
			}
		}
		if varies(l.RatePaise, l.ReferenceRatePaise, t.RateToleranceBps) {
			held = true
		}
		tax = tax.add(sp)
		taxable += base
		lines = append(lines, Line{GRNID: l.GRNID, GRNLineNo: l.GRNLineNo, Kind: l.Kind, ItemID: l.ItemID, Description: l.Description,
			HSN: l.HSN, GSTRateBps: l.GSTRateBps, Qty: l.Qty, RatePaise: l.RatePaise, TaxablePaise: base,
			GrossPaise: gross, TradeDiscountBps: l.TradeDiscountBps, SchemeDiscountPaise: l.SchemeDiscountPaise, CashDiscountBps: l.CashDiscountBps, DiscountPaise: discount,
			CGSTPaise: sp.CGST, SGSTPaise: sp.SGST, IGSTPaise: sp.IGST, ReferenceRatePaise: l.ReferenceRatePaise})
	}
	return lines, tax, taxable, held, nil
}

// NetRatePaise is the line's unit value after its discounts, half up: what a debit note values a unit at.
func (l Line) NetRatePaise() int64 {
	if l.Qty <= 0 {
		return 0
	}
	return (l.TaxablePaise*2 + l.Qty) / (l.Qty * 2)
}

// varies reports whether rate differs from the reference rate by more than tolBps of it. A reference
// of 0 (goods received free) holds any charged rate.
func varies(rate, refRate int64, tolBps int) bool {
	diff := rate - refRate
	if diff < 0 {
		diff = -diff
	}
	return diff*10000 > refRate*int64(tolBps)
}

// check refuses terms a bill cannot be judged by: negative terms or tolerances, an invoice tolerance
// past [MaxRoundOffPaise], a missing state code.
func (t Terms) check() error {
	if t.PaymentTermsDays < 0 || t.RateToleranceBps < 0 {
		return fmt.Errorf("%w: terms must be >= 0", ErrInvalid)
	}
	if t.InvoiceTotalTolerancePaise < 0 || t.InvoiceTotalTolerancePaise > MaxRoundOffPaise {
		return fmt.Errorf("%w: the invoice total tolerance must be 0..%d paise", ErrInvalid, MaxRoundOffPaise)
	}
	if t.SupplierState == "" || t.CompanyState == "" {
		return fmt.Errorf("%w: the supplier's and the company's state codes are required", ErrInvalid)
	}
	return nil
}

// New constructs a bill. It is held for review when a rate varies from its reference beyond the
// tolerance; it is refused when the supplier's invoice total is further from the lines than the
// company's tolerance.
func New(in NewInput) (*Bill, error) {
	if err := fieldcheck.UUID(ErrInvalid, "id", in.ID.String()); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "tenant_id", in.TenantID.String()); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "actor", in.Actor.String()); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "supplier_id", in.SupplierID); err != nil {
		return nil, err
	}
	no, err := fieldcheck.Text(ErrInvalid, "invoice_no", in.InvoiceNo, 100, false)
	if err != nil {
		return nil, err
	}
	key := InvoiceKey(no)
	if key == "" || in.NumberSeq <= 0 || in.BillDate.IsZero() {
		return nil, fmt.Errorf("%w: invoice_no with a letter or digit, number_seq and bill_date are required", ErrInvalid)
	}
	if err := in.Terms.check(); err != nil {
		return nil, err
	}
	if err := CheckInvoiceTotal(in.InvoiceTotalPaise); err != nil {
		return nil, err
	}
	if len(in.Lines) == 0 {
		return nil, errLineCount()
	}
	a, err := Calculate(in.Lines, in.Charges, in.TCSPaise, in.Terms)
	if err != nil {
		return nil, err
	}
	roundOff, within := a.RoundOff(in.InvoiceTotalPaise, in.Terms.InvoiceTotalTolerancePaise)
	if !within {
		return nil, &TotalMismatchError{InvoiceTotalPaise: in.InvoiceTotalPaise, ComputedTotalPaise: a.ComputedTotalPaise,
			TolerancePaise: in.Terms.InvoiceTotalTolerancePaise, Parts: a.parts()}
	}
	now := in.Now.UTC()
	review := ReviewOK
	if a.held {
		review = ReviewNeedsReview
	}
	b := &Bill{supplier: in.Supplier, id: in.ID, tenantID: in.TenantID, numberSeq: in.NumberSeq, supplierID: in.SupplierID, invoiceNo: no, invoiceKey: key,
		fiscalYear: FiscalYear(in.BillDate), billDate: in.BillDate.UTC(),
		dueOn:  DueOn(in.BillDate.UTC(), in.Terms.PaymentTermsDays, in.Terms.MSMECapped),
		review: review, itcEligible: in.ITCEligible && in.Terms.SupplierRegistered,
		supplierState: in.Terms.SupplierState, companyState: in.Terms.CompanyState,
		lines: a.Lines, tax: a.Tax, taxable: a.TaxablePaise, roundOff: roundOff,
		charges: a.Charges, discount: a.DiscountPaise, chargesTaxable: a.ChargesTaxablePaise, chargesExempt: a.ChargesExemptPaise, tcs: in.TCSPaise, outstanding: in.InvoiceTotalPaise,
		createdAt: now, updatedAt: now, createdBy: in.Actor, status: StatusLive}
	b.recordEvent(Posted{BillID: b.id, TenantID: b.tenantID, SupplierID: b.supplierID, At: now})
	return b, nil
}

// AcceptVariance releases a bill held for a rate variance. Maker-checker: the member who entered the
// bill cannot release it ([ErrOwnBill]).
func (b *Bill) AcceptVariance(by memberid.ID, now time.Time) error {
	if b.status == StatusCancelled {
		return ErrCancelled
	}
	if b.review != ReviewNeedsReview {
		return ErrNothingToAccept
	}
	if err := fieldcheck.UUID(ErrInvalid, "actor", by.String()); err != nil {
		return err
	}
	if by == b.createdBy || slices.Contains(b.revisedBy, by) {
		return ErrOwnBill
	}
	b.review = ReviewOK
	b.varianceAcceptedBy = by
	b.touch(now)
	b.varianceAcceptedAt = b.updatedAt
	b.recordEvent(VarianceAccepted{BillID: b.id, TenantID: b.tenantID, SupplierID: b.supplierID, At: b.updatedAt})
	return nil
}

// ApplyPayment takes amount off what is owed. A held bill takes none.
func (b *Bill) ApplyPayment(amount int64, now time.Time) error {
	if b.status == StatusCancelled {
		return ErrCancelled
	}
	if b.review == ReviewNeedsReview {
		return ErrNeedsReview
	}
	if err := b.take(amount); err != nil {
		return err
	}
	b.paid += amount
	b.touch(now)
	b.recordEvent(Paid{BillID: b.id, TenantID: b.tenantID, SupplierID: b.supplierID, At: b.updatedAt})
	return nil
}

// ApplyDebit takes the amount of a debit note off what is owed. A held bill takes none.
func (b *Bill) ApplyDebit(amount int64, now time.Time) error {
	if b.status == StatusCancelled {
		return ErrCancelled
	}
	if b.review == ReviewNeedsReview {
		return ErrNeedsReview
	}
	if err := b.take(amount); err != nil {
		return err
	}
	b.debited += amount
	b.touch(now)
	b.recordEvent(Debited{BillID: b.id, TenantID: b.tenantID, SupplierID: b.supplierID, At: b.updatedAt})
	return nil
}

// ReversePayment puts back on what is owed an amount a payment or an opening credit settled, when that
// application is reversed. It refuses only an amount the bill was never paid ([ErrInvalid]): for one it was paid
// it never refuses, whatever was paid or debited since (it only raises the outstanding). A held bill takes it
// back too. It records [PaymentReversed].
func (b *Bill) ReversePayment(amount int64, now time.Time) error {
	if amount <= 0 || amount > b.paid {
		return fmt.Errorf("%w: %d asked back of %d paid", ErrInvalid, amount, b.paid)
	}
	b.paid -= amount
	b.outstanding += amount
	b.touch(now)
	b.recordEvent(PaymentReversed{BillID: b.id, TenantID: b.tenantID, SupplierID: b.supplierID, AmountPaise: amount, At: b.updatedAt})
	return nil
}

// ReverseDebit puts a debit note's amount back on what is owed: the compensation of the lock [Bill.ApplyDebit]
// took when the note was issued and the note then failed, or the undoing of an application of a bill-less
// note's credit (apply-credit spec 2026-12-14). It refuses only an amount the bill never debited ([ErrInvalid]):
// for an amount it did debit it never refuses, whatever was paid meanwhile (it only raises the outstanding).
func (b *Bill) ReverseDebit(noteID string, amount int64, now time.Time) error {
	if amount <= 0 || amount > b.debited {
		return fmt.Errorf("%w: %d asked back of %d debited", ErrInvalid, amount, b.debited)
	}
	b.debited -= amount
	b.outstanding += amount
	b.touch(now)
	b.recordEvent(DebitReversed{BillID: b.id, TenantID: b.tenantID, SupplierID: b.supplierID, NoteID: noteID, AmountPaise: amount, At: b.updatedAt})
	return nil
}

// Balance is what a bill owes as it stands: the fields a settlement of it reads (its review hold, its date and what
// is outstanding), taken from the whole bill ([Bill.Balance]) or read alone (a credit write checking its targets in
// one read before its first write).
type Balance struct {
	ID          ID
	Review      Review
	BillDate    time.Time
	Outstanding int64
}

// CheckTake is the refusal of taking amount off what is owed ([Bill.ApplyPayment], [Bill.ApplyDebit]), or nil: a
// non-positive amount is [ErrInvalid], more than is owed [ErrExceedsOutstanding]. It is pure, the one place of the
// rule: the bill's own take asks it, and so can a writer deciding a refusal before its first write.
func (b Balance) CheckTake(amount int64) error {
	if amount <= 0 {
		return fmt.Errorf("%w: amount must be > 0", ErrInvalid)
	}
	if amount > b.Outstanding {
		return fmt.Errorf("%w: %d owed, %d asked", ErrExceedsOutstanding, b.Outstanding, amount)
	}
	return nil
}

// Balance is the bill's [Balance] as it stands.
func (b *Bill) Balance() Balance {
	return Balance{ID: b.id, Review: b.review, BillDate: b.billDate, Outstanding: b.outstanding}
}

func (b *Bill) take(amount int64) error {
	if err := b.Balance().CheckTake(amount); err != nil {
		return err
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
	ID                 ID
	TenantID           tenancy.ID
	NumberSeq          int64
	SupplierID         string
	InvoiceNo          string
	InvoiceKey         string
	FiscalYear         string
	BillDate           time.Time
	DueOn              time.Time
	Review             Review
	ITCEligible        bool
	SupplierState      string
	CompanyState       string
	Lines              []Line
	Tax                Tax
	Taxable            int64
	RoundOff           int64
	Charges            []Charge
	Discount           int64
	ChargesTaxable     int64
	ChargesExempt      int64
	TCS                int64
	Paid               int64
	Debited            int64
	Outstanding        int64
	VarianceAcceptedBy memberid.ID
	VarianceAcceptedAt time.Time
	Version            int64
	CreatedAt          time.Time
	UpdatedAt          time.Time
	CreatedBy          memberid.ID
	Status             Status
	Cancellation       Cancellation
	Supplier           company.Supplier
	RevisedBy          []memberid.ID
}

// UnmarshalFromDB rehydrates without validating or emitting events.
func UnmarshalFromDB(s Snapshot) *Bill {
	return &Bill{revisedBy: s.RevisedBy, supplier: s.Supplier, id: s.ID, tenantID: s.TenantID, numberSeq: s.NumberSeq, supplierID: s.SupplierID, invoiceNo: s.InvoiceNo,
		invoiceKey: s.InvoiceKey, fiscalYear: s.FiscalYear, billDate: s.BillDate, dueOn: s.DueOn, review: s.Review,
		itcEligible: s.ITCEligible, supplierState: s.SupplierState, companyState: s.CompanyState, lines: s.Lines, tax: s.Tax,
		taxable: s.Taxable, roundOff: s.RoundOff, charges: s.Charges, discount: s.Discount, chargesTaxable: s.ChargesTaxable, chargesExempt: s.ChargesExempt, tcs: s.TCS, paid: s.Paid, debited: s.Debited, outstanding: s.Outstanding,
		varianceAcceptedBy: s.VarianceAcceptedBy, varianceAcceptedAt: s.VarianceAcceptedAt, version: s.Version,
		createdAt: s.CreatedAt, updatedAt: s.UpdatedAt, createdBy: s.CreatedBy, status: s.Status, cancellation: s.Cancellation}
}

// Supplier is the supplier as the bill was entered.
func (b *Bill) Supplier() company.Supplier { return b.supplier }

// ID returns the primary key.
func (b *Bill) ID() ID { return b.id }

// TenantID returns the owning company.
func (b *Bill) TenantID() tenancy.ID { return b.tenantID }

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

// Taxable returns the value GST is charged on: the lines after discount and the taxable charges.
func (b *Bill) Taxable() int64 { return b.taxable }

// RoundOff is the round-off line: the supplier's invoice total less the lines and their tax.
func (b *Bill) RoundOff() int64 { return b.roundOff }

// Total is the invoice value as the supplier's invoice states it (taxable value, tax, exempt charges, TCS and
// round-off).
func (b *Bill) Total() int64 { return b.taxable + b.tax.Total() + b.chargesExempt + b.tcs + b.roundOff }

// Charges returns a copy of the header charges.
func (b *Bill) Charges() []Charge { return append([]Charge(nil), b.charges...) }

// Discount returns the sum of the lines' discounts.
func (b *Bill) Discount() int64 { return b.discount }

// ChargesTaxable returns the charges GST is worked out on (part of [Bill.Taxable]).
func (b *Bill) ChargesTaxable() int64 { return b.chargesTaxable }

// ChargesExempt returns the charges without GST.
func (b *Bill) ChargesExempt() int64 { return b.chargesExempt }

// TCS returns the tax collected at source on the invoice.
func (b *Bill) TCS() int64 { return b.tcs }

// Paid returns what payments have settled.
func (b *Bill) Paid() int64 { return b.paid }

// Debited returns what debit notes have taken off.
func (b *Bill) Debited() int64 { return b.debited }

// Outstanding returns what is still owed.
func (b *Bill) Outstanding() int64 { return b.outstanding }

// VarianceAcceptedBy returns who released a held bill, or "".
func (b *Bill) VarianceAcceptedBy() memberid.ID { return b.varianceAcceptedBy }

// VarianceAcceptedAt returns when a held bill was released, or the zero time.
func (b *Bill) VarianceAcceptedAt() time.Time { return b.varianceAcceptedAt }

// Version is the optimistic-concurrency token.
func (b *Bill) Version() int64 { return b.version }

// CreatedAt returns the creation instant.
func (b *Bill) CreatedAt() time.Time { return b.createdAt }

// UpdatedAt returns the last change.
func (b *Bill) UpdatedAt() time.Time { return b.updatedAt }

// CreatedBy returns the member that entered the bill.
func (b *Bill) CreatedBy() memberid.ID { return b.createdBy }

// PullEvents drains the recorded domain events.
func (b *Bill) PullEvents() []Event {
	out := b.events
	b.events = nil
	return out
}

func (b *Bill) recordEvent(e Event) { b.events = append(b.events, e) }
