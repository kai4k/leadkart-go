// Package invoice owns the [Invoice] aggregate — the immutable tax document
// issued after an order is packed (BRD §6.4 + §A-014 + ADR 0063 §3).
//
// Key invariants:
//   - APPEND-ONLY: no mutator; only New + UnmarshalFromDB.
//   - GAPLESS NUMBERING: invoice_number allocated by [invoicenumber.Allocator]
//     inside the same tx so rollback reverts the counter — never via Postgres
//     SEQUENCE nextval(), which burns numbers on rollback and breaks GSTR-1.
//   - TENANT-SCOPED: composite PK (tenant_id, id); RLS+FORCE.
//
// The command handler allocates the Number and passes it in; Invoice never
// calls Allocator directly (allocation must be in the same tx as Insert).
package invoice

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// ErrInvalid is the sentinel for ctor invariant violations. Map to HTTP 422.
var ErrInvalid = errors.New("invoice: invalid")

// ID is a UUIDv7.
type ID string

// IsZero reports whether id is unset.
func (id ID) IsZero() bool { return id == "" }

// String implements [fmt.Stringer].
func (id ID) String() string { return string(id) }

// TaxLine is the per-HSN tax breakdown row — one entry per distinct
// (HSNCode, GSTRateBps) pair. Required for GSTR-1 export.
type TaxLine struct {
	HSNCode           string
	GSTRateBps        int32 // basis points (12% = 1200) per inventory canon
	TaxableValuePaise int64
	TaxAmountPaise    int64
}

// Validate runs the per-line invariants.
func (tl TaxLine) Validate() error {
	if strings.TrimSpace(tl.HSNCode) == "" {
		return fmt.Errorf("%w: tax_line.hsn_code required", ErrInvalid)
	}
	if tl.GSTRateBps < 0 || tl.GSTRateBps > 10000 {
		return fmt.Errorf("%w: tax_line.gst_rate_bps must be 0..10000 (got %d)", ErrInvalid, tl.GSTRateBps)
	}
	if tl.TaxableValuePaise < 0 {
		return fmt.Errorf("%w: tax_line.taxable_value_paise must be >= 0", ErrInvalid)
	}
	if tl.TaxAmountPaise < 0 {
		return fmt.Errorf("%w: tax_line.tax_amount_paise must be >= 0", ErrInvalid)
	}
	return nil
}

// Invoice is the aggregate root. Append-only.
type Invoice struct {
	id                   ID
	tenantID             tenant.ID
	orderID              order.ID
	number               invoicenumber.Number
	lineItems            []quotation.LineItem
	taxLines             []TaxLine
	taxBasis             quotation.TaxBasis
	totals               quotation.Totals
	issuedAt             time.Time
	issuedByMembershipID membership.ID
	termsDays            int
	dueOn                time.Time
}

// MaxTermsDays bounds the credit terms of an invoice (the column's CHECK).
const MaxTermsDays = 365

// NewInput carries all fields for [New]. Assembled by the command handler
// after allocating the Number via [invoicenumber.Allocator].
type NewInput struct {
	ID        ID
	TenantID  tenant.ID
	OrderID   order.ID
	Number    invoicenumber.Number
	LineItems []quotation.LineItem
	TaxLines  []TaxLine
	// TaxBasis and Totals are the order's (order.Order.TaxBasis / Totals): the invoice prints what
	// the order was made for, by head, with its place of supply.
	TaxBasis             quotation.TaxBasis
	Totals               quotation.Totals
	IssuedAt             time.Time
	IssuedByMembershipID membership.ID
	// TermsDays is the credit terms the invoice was issued on; DueOn is the printed due date
	// (the invoice's business date plus the terms, a date at midnight UTC). Both are written
	// once and never change.
	TermsDays int
	DueOn     time.Time
}

// maxRoundOffPaise bounds a round-off line: a total rounded to the nearest rupee moves by at most 50 paise.
const maxRoundOffPaise = 50

// checkTotals enforces the money shape of a tax invoice: non-negative amounts, the heads the place of
// supply allows (IGST between states, CGST + SGST within one), a round-off within half a rupee, and
// grand total = subtotal + tax + round-off.
func checkTotals(t quotation.Totals, b quotation.TaxBasis) error {
	if err := b.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if t.SubtotalPaise < 0 || t.Tax.CGST < 0 || t.Tax.SGST < 0 || t.Tax.IGST < 0 || t.GrandTotalPaise < 0 {
		return fmt.Errorf("%w: amounts must be >= 0", ErrInvalid)
	}
	if b.Interstate() && t.Tax.CGST+t.Tax.SGST != 0 {
		return fmt.Errorf("%w: a supply between states carries IGST only", ErrInvalid)
	}
	if !b.Interstate() && t.Tax.IGST != 0 {
		return fmt.Errorf("%w: a supply within the state carries CGST and SGST only", ErrInvalid)
	}
	if t.RoundOffPaise < -maxRoundOffPaise || t.RoundOffPaise > maxRoundOffPaise {
		return fmt.Errorf("%w: round_off_paise must be within ±%d", ErrInvalid, maxRoundOffPaise)
	}
	if t.GrandTotalPaise != t.SubtotalPaise+t.TaxPaise()+t.RoundOffPaise {
		return fmt.Errorf("%w: grand_total_paise (%d) must equal subtotal (%d) + tax (%d) + round-off (%d)",
			ErrInvalid, t.GrandTotalPaise, t.SubtotalPaise, t.TaxPaise(), t.RoundOffPaise)
	}
	return nil
}

// New constructs an Invoice. Validates every invariant.
func New(in NewInput) (*Invoice, error) {
	if in.ID.IsZero() {
		return nil, fmt.Errorf("%w: id required", ErrInvalid)
	}
	if in.TenantID == "" {
		return nil, fmt.Errorf("%w: tenant_id required", ErrInvalid)
	}
	if in.OrderID == "" {
		return nil, fmt.Errorf("%w: order_id required", ErrInvalid)
	}
	if in.Number.IsZero() {
		return nil, fmt.Errorf("%w: invoice_number required (allocate via invoicenumber.Allocator)", ErrInvalid)
	}
	if in.Number.Kind() != invoicenumber.KindInvoice {
		return nil, fmt.Errorf("%w: invoice_number.kind must be %s (got %s)",
			ErrInvalid, invoicenumber.KindInvoice, in.Number.Kind())
	}
	if len(in.LineItems) == 0 {
		return nil, fmt.Errorf("%w: line_items must be non-empty", ErrInvalid)
	}
	for i := range in.LineItems {
		if err := in.LineItems[i].Validate(); err != nil {
			return nil, fmt.Errorf("%w: item[%d]: %w", ErrInvalid, i, err)
		}
	}
	for i := range in.TaxLines {
		if err := in.TaxLines[i].Validate(); err != nil {
			return nil, fmt.Errorf("%w: tax_line[%d]: %w", ErrInvalid, i, err)
		}
	}
	if err := checkTotals(in.Totals, in.TaxBasis); err != nil {
		return nil, err
	}
	if in.IssuedAt.IsZero() {
		return nil, fmt.Errorf("%w: issued_at required", ErrInvalid)
	}
	if in.IssuedByMembershipID == "" {
		return nil, fmt.Errorf("%w: issued_by_membership_id required", ErrInvalid)
	}
	if in.TermsDays < 0 || in.TermsDays > MaxTermsDays {
		return nil, fmt.Errorf("%w: terms_days must be 0..%d (got %d)", ErrInvalid, MaxTermsDays, in.TermsDays)
	}
	if in.DueOn.IsZero() {
		return nil, fmt.Errorf("%w: due_on required", ErrInvalid)
	}

	items := make([]quotation.LineItem, len(in.LineItems))
	copy(items, in.LineItems)
	taxes := make([]TaxLine, len(in.TaxLines))
	copy(taxes, in.TaxLines)

	return &Invoice{
		id:                   in.ID,
		tenantID:             in.TenantID,
		orderID:              in.OrderID,
		number:               in.Number,
		lineItems:            items,
		taxLines:             taxes,
		taxBasis:             in.TaxBasis,
		totals:               in.Totals,
		issuedAt:             in.IssuedAt,
		issuedByMembershipID: in.IssuedByMembershipID,
		termsDays:            in.TermsDays,
		dueOn:                in.DueOn,
	}, nil
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID                   ID
	TenantID             tenant.ID
	OrderID              order.ID
	Number               invoicenumber.Number
	LineItems            []quotation.LineItem
	TaxLines             []TaxLine
	TaxBasis             quotation.TaxBasis
	Totals               quotation.Totals
	IssuedAt             time.Time
	IssuedByMembershipID membership.ID
	TermsDays            int
	DueOn                time.Time
}

// UnmarshalFromDB rehydrates the aggregate without re-validating.
func UnmarshalFromDB(s Snapshot) *Invoice {
	items := make([]quotation.LineItem, len(s.LineItems))
	copy(items, s.LineItems)
	taxes := make([]TaxLine, len(s.TaxLines))
	copy(taxes, s.TaxLines)
	return &Invoice{
		id:                   s.ID,
		tenantID:             s.TenantID,
		orderID:              s.OrderID,
		number:               s.Number,
		lineItems:            items,
		taxLines:             taxes,
		taxBasis:             s.TaxBasis,
		totals:               s.Totals,
		issuedAt:             s.IssuedAt,
		issuedByMembershipID: s.IssuedByMembershipID,
		termsDays:            s.TermsDays,
		dueOn:                s.DueOn,
	}
}

// ID returns the aggregate identity.
func (inv *Invoice) ID() ID { return inv.id }

// TenantID returns the owning tenant.
func (inv *Invoice) TenantID() tenant.ID { return inv.tenantID }

// OrderID returns the source order.
func (inv *Invoice) OrderID() order.ID { return inv.orderID }

// Number returns the gapless invoice number.
func (inv *Invoice) Number() invoicenumber.Number { return inv.number }

// LineItems returns a defensive copy of the frozen items snapshot.
func (inv *Invoice) LineItems() []quotation.LineItem {
	out := make([]quotation.LineItem, len(inv.lineItems))
	copy(out, inv.lineItems)
	return out
}

// TaxLines returns a defensive copy of the per-HSN tax breakdown.
func (inv *Invoice) TaxLines() []TaxLine {
	out := make([]TaxLine, len(inv.taxLines))
	copy(out, inv.taxLines)
	return out
}

// SubtotalPaise returns the sum of taxable values in paise.
func (inv *Invoice) SubtotalPaise() int64 { return inv.totals.SubtotalPaise }

// TaxPaise returns the total tax in paise, all heads.
func (inv *Invoice) TaxPaise() int64 { return inv.totals.TaxPaise() }

// GrandTotalPaise returns subtotal + tax + round-off in paise.
func (inv *Invoice) GrandTotalPaise() int64 { return inv.totals.GrandTotalPaise }

// Totals returns the invoice's money by head.
func (inv *Invoice) Totals() quotation.Totals { return inv.totals }

// TaxBasis returns the place of supply and company state the invoice was issued on.
func (inv *Invoice) TaxBasis() quotation.TaxBasis { return inv.taxBasis }

// IssuedAt returns the issue timestamp.
func (inv *Invoice) IssuedAt() time.Time { return inv.issuedAt }

// TermsDays returns the credit terms the invoice was issued on.
func (inv *Invoice) TermsDays() int { return inv.termsDays }

// DueOn returns the printed due date (a date at midnight UTC); it never changes.
func (inv *Invoice) DueOn() time.Time { return inv.dueOn }

// IssuedByMembershipID returns the membership that issued this invoice.
func (inv *Invoice) IssuedByMembershipID() membership.ID { return inv.issuedByMembershipID }
