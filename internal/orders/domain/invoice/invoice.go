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

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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

// TaxLine is the per-HSN summary of a tax invoice: one row per distinct (HSNCode, GSTRateBps), required
// on a B2B GST invoice and the source of the GSTR-1 HSN table. The heads are the sums of the lines' own
// heads (each line rounded per head, as the invoice's totals are), so the rows add up to the invoice's
// taxable value and tax exactly. HSNCode is never empty: [BuildTaxLines] refuses a line without one.
type TaxLine struct {
	HSNCode string
	// UQC is the GST unit quantity code of Quantity (GSTR-1 table 12): UQCPacks, since every sales line
	// counts the product's sale packs.
	UQC string
	// Quantity is the sum of the lines' quantities (sale packs).
	Quantity          int64
	GSTRateBps        int32 // basis points (18% = 1800)
	TaxableValuePaise int64
	CGSTPaise         int64
	SGSTPaise         int64
	IGSTPaise         int64
	// TaxAmountPaise is CGST + SGST + IGST.
	TaxAmountPaise int64
}

// UQCPacks is the unit quantity code of a sales line's quantity (GOR-M7). A quotation, order or
// invoice line counts the product's sale packs (the product master's pack_size describes one pack), so
// the quantity's UQC is PAC whatever the pack holds; a product sold in another unit would need a unit
// of sale on the product master first.
const UQCPacks = "PAC"

// BuildTaxLines summarises items by (HSN, rate) on basis by rule, in the order each pair first appears.
// A line without an HSN is [ErrInvalid]: GSTR-1 needs one on every taxable sale.
func BuildTaxLines(items []quotation.LineItem, basis quotation.TaxBasis, rule quotation.TaxRule) ([]TaxLine, error) {
	amounts, err := quotation.LineAmounts(items, basis, rule)
	if err != nil {
		return nil, err
	}
	return summarise(items, amounts)
}

// summarise groups the lines' own amounts by (HSN, rate): each row's figures are the sums of its lines',
// so the rows add up to the document exactly.
func summarise(items []quotation.LineItem, amounts []quotation.LineAmount) ([]TaxLine, error) {
	type key struct {
		hsn  string
		rate int32
	}
	idx := map[key]int{}
	var out []TaxLine
	for i, it := range items {
		k := key{hsn: strings.TrimSpace(it.HSN), rate: it.GstRateBps}
		if k.hsn == "" {
			// GSTR-1 needs an HSN on every taxable sale; pricing refuses a product without one
			return nil, fmt.Errorf("%w: item[%d] has no HSN code", ErrInvalid, i)
		}
		j, seen := idx[k]
		if !seen {
			j = len(out)
			idx[k] = j
			out = append(out, TaxLine{HSNCode: k.hsn, UQC: UQCPacks, GSTRateBps: k.rate})
		}
		a := amounts[i]
		out[j].Quantity += int64(it.Quantity)
		out[j].TaxableValuePaise += a.TaxablePaise
		out[j].CGSTPaise += a.Tax.CGST
		out[j].SGSTPaise += a.Tax.SGST
		out[j].IGSTPaise += a.Tax.IGST
		out[j].TaxAmountPaise += a.Tax.Total()
	}
	return out, nil
}

// Issuer is who issued an invoice, an author pair (plan 1's shape): the member who issued it, or the LeadKart
// operator's person who issued it inside the company's operator scope (ADR 0080), with no membership. Exactly one is set.
type Issuer struct {
	MembershipID     memberid.ID
	OperatorPersonID string
}

// check refuses an issuer that is not exactly one of the member and the operator person.
func (i Issuer) check() error {
	if (i.MembershipID == "") == (i.OperatorPersonID == "") {
		return fmt.Errorf("%w: the issuer is exactly one of the member and the operator person", ErrInvalid)
	}
	return nil
}

// Invoice is the aggregate root. Append-only.
type Invoice struct {
	id        ID
	tenantID  tenancy.ID
	orderID   order.ID
	number    invoicenumber.Number
	lineItems []quotation.LineItem
	taxLines  []TaxLine
	taxBasis  quotation.TaxBasis
	totals    quotation.Totals
	issuedAt  time.Time
	issuer    Issuer
	termsDays int
	dueOn     time.Time
	buyer     Buyer
	seller    Seller
	payment   Payment
	terms     Terms
}

// MaxTermsDays bounds the credit terms of an invoice (the column's CHECK).
const MaxTermsDays = 365

// NewInput carries all fields for [New]. Assembled by the command handler
// after allocating the Number via [invoicenumber.Allocator].
type NewInput struct {
	ID        ID
	TenantID  tenancy.ID
	OrderID   order.ID
	Buyer     Buyer
	Seller    Seller
	Payment   Payment
	Terms     Terms
	Number    invoicenumber.Number
	LineItems []quotation.LineItem
	// TaxBasis and Totals are the order's (order.Order.TaxBasis / Totals): the invoice prints what
	// the order was made for, by head, with its place of supply. New checks Totals against the lines
	// worked out by TaxRule (gsttax.Sales, injected by the app layer) and builds the per-HSN summary.
	TaxBasis quotation.TaxBasis
	Totals   quotation.Totals
	TaxRule  quotation.TaxRule
	IssuedAt time.Time
	// Issuer is who issued the invoice: the member, or the LeadKart operator's person inside the company's operator
	// scope (exactly one, migration 20261217010004).
	Issuer Issuer
	// TermsDays is the credit terms the invoice was issued on; DueOn is the printed due date
	// (the invoice's business date plus the terms, a date at midnight UTC). Both are written
	// once and never change.
	TermsDays int
	DueOn     time.Time
}

// checkTotals enforces the money of a tax invoice: its totals are exactly what its lines come to on its
// basis by the rule (the heads the place of supply allows, each line rounded per head, the round-off),
// and the per-HSN summary is built from the same lines, so it adds up to them.
func checkTotals(in NewInput) ([]TaxLine, error) {
	if err := in.TaxBasis.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if in.TaxRule == nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, quotation.ErrNoTaxRule)
	}
	// one pass over the lines: the totals and the summary come from the same amounts (GOR-M4)
	amounts, err := quotation.LineAmounts(in.LineItems, in.TaxBasis, in.TaxRule)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if want := quotation.SumTotals(amounts, in.TaxBasis, in.TaxRule); in.Totals != want {
		return nil, fmt.Errorf("%w: totals %+v are not what the lines come to (%+v)", ErrInvalid, in.Totals, want)
	}
	lines, err := summarise(in.LineItems, amounts)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return lines, nil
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
	if in.Buyer.LeadID == "" || in.Buyer.Name == "" {
		return nil, fmt.Errorf("%w: the buyer's customer id and name are required", ErrInvalid)
	}
	if in.Seller.GSTIN == "" {
		return nil, fmt.Errorf("%w: the seller's GSTIN is required", ErrInvalid)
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
	taxes, err := checkTotals(in)
	if err != nil {
		return nil, err
	}
	if in.IssuedAt.IsZero() {
		return nil, fmt.Errorf("%w: issued_at required", ErrInvalid)
	}
	if err := in.Issuer.check(); err != nil {
		return nil, err
	}
	if in.TermsDays < 0 || in.TermsDays > MaxTermsDays {
		return nil, fmt.Errorf("%w: terms_days must be 0..%d (got %d)", ErrInvalid, MaxTermsDays, in.TermsDays)
	}
	if in.DueOn.IsZero() {
		return nil, fmt.Errorf("%w: due_on required", ErrInvalid)
	}

	items := make([]quotation.LineItem, len(in.LineItems))
	copy(items, in.LineItems)

	return &Invoice{
		id:        in.ID,
		tenantID:  in.TenantID,
		orderID:   in.OrderID,
		buyer:     in.Buyer,
		seller:    in.Seller,
		payment:   in.Payment,
		terms:     in.Terms,
		number:    in.Number,
		lineItems: items,
		taxLines:  taxes,
		taxBasis:  in.TaxBasis,
		totals:    in.Totals,
		issuedAt:  in.IssuedAt,
		issuer:    in.Issuer,
		termsDays: in.TermsDays,
		dueOn:     in.DueOn,
	}, nil
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID        ID
	TenantID  tenancy.ID
	OrderID   order.ID
	Buyer     Buyer
	Seller    Seller
	Payment   Payment
	Terms     Terms
	Number    invoicenumber.Number
	LineItems []quotation.LineItem
	TaxLines  []TaxLine
	TaxBasis  quotation.TaxBasis
	Totals    quotation.Totals
	IssuedAt  time.Time
	Issuer    Issuer
	TermsDays int
	DueOn     time.Time
}

// UnmarshalFromDB rehydrates the aggregate without re-validating.
func UnmarshalFromDB(s Snapshot) *Invoice {
	items := make([]quotation.LineItem, len(s.LineItems))
	copy(items, s.LineItems)
	taxes := make([]TaxLine, len(s.TaxLines))
	copy(taxes, s.TaxLines)
	return &Invoice{
		id:        s.ID,
		tenantID:  s.TenantID,
		orderID:   s.OrderID,
		buyer:     s.Buyer,
		seller:    s.Seller,
		payment:   s.Payment,
		terms:     s.Terms,
		number:    s.Number,
		lineItems: items,
		taxLines:  taxes,
		taxBasis:  s.TaxBasis,
		totals:    s.Totals,
		issuedAt:  s.IssuedAt,
		issuer:    s.Issuer,
		termsDays: s.TermsDays,
		dueOn:     s.DueOn,
	}
}

// ID returns the aggregate identity.
func (inv *Invoice) ID() ID { return inv.id }

// TenantID returns the owning tenant.
func (inv *Invoice) TenantID() tenancy.ID { return inv.tenantID }

// Buyer returns the customer as the invoice was issued to them; it never changes.
func (inv *Invoice) Buyer() Buyer { return inv.buyer }

// Seller returns the company as it printed itself on the invoice; it never changes.
func (inv *Invoice) Seller() Seller { return inv.seller }

// Payment returns how the invoice asks to be paid.
func (inv *Invoice) Payment() Payment { return inv.payment }

// Terms returns the terms printed on the invoice.
func (inv *Invoice) Terms() Terms { return inv.terms }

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

// EwayValuePaise is the consignment value an e-way bill is judged on: the taxed lines' value and tax, without
// exempt goods or the round-off.
func (inv *Invoice) EwayValuePaise() int64 {
	var v int64
	for _, l := range inv.taxLines {
		if l.GSTRateBps > 0 {
			v += l.TaxableValuePaise + l.TaxAmountPaise
		}
	}
	return v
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

// Issuer returns who issued this invoice: the member, or the operator's person.
func (inv *Invoice) Issuer() Issuer { return inv.issuer }
