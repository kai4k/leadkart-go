// Package creditnote owns the [CreditNote] aggregate — the immutable
// financial reversal document issued when an order is cancelled
// POST-DELIVERY (per BRD §6.4 + §A-014 + ADR 0063 §3).
//
// Two flavours, both modelled here, distinguished by [Kind]:
//
//   - "credit_note" — post-delivery reversal (`CDN/...` prefix).
//     Issued when a customer returns goods OR claims a billing error
//     against an already-delivered invoice.
//   - "cancellation_note" — pre-delivery cancellation (`CN/...` prefix).
//     Issued when an order is cancelled AFTER invoicing but BEFORE
//     dispatch.
//
// Both write to the SAME orders.credit_notes table — the Kind
// discriminator + the separate `invoicenumber.Allocator` sequences
// keep them numerically distinct. (Modelling them as one aggregate
// keeps the audit query "show all reversals for this invoice" simple.)
//
// Invariants:
//
//   - APPEND-ONLY. Once issued, never updated.
//   - It carries its GST (GOR-I6, gst.go): the invoice lines it credits, by
//     taxable value, each with the line's HSN, rate and heads worked out on the
//     invoice's place of supply by the invoice's rule; amount = taxable + heads +
//     round-off. No line is credited past what it still stands for.
//   - It may carry the units returned, by batch and condition (returns.go).
//   - Each CreditNote references EXACTLY ONE Invoice, or (a credit note for goods
//     billed before the books began here) exactly one opening bill. Partial
//     reversals (multiple CDNs against one invoice) are permitted —
//     the partial unique index on (tenant_id, invoice_id, kind=cancellation_note)
//     prevents a SECOND cancellation_note but allows multiple credit_notes
//     for return scenarios.
package creditnote

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// MaxReasonChars mirrors the CHECK on orders.credit_notes.reason.
const MaxReasonChars = 1000

// ErrInvalid is the sentinel for ctor invariant violations.
var ErrInvalid = errors.New("creditnote: invalid")

// ErrExceedsInvoice — the notes on an invoice (existing + the new one) would
// add up to more than the invoice's grand total. Map to HTTP 422.
var ErrExceedsInvoice = errors.New("creditnote: notes would exceed the invoice total")

// MaxCreditNotesPerInvoice caps the credit notes one invoice may carry (RG2-M11). Credit notes are
// post-delivery returns issued by hand, a handful per invoice; the cap is a real bound on the rows the
// order's credit-note list answers (the money cap bounds their sum, not their count). The one
// cancellation note an invoice may also carry (a unique index) does not count toward it.
const MaxCreditNotesPerInvoice = 50

// ErrTooManyCreditNotes — the invoice already carries [MaxCreditNotesPerInvoice] credit notes. Map to
// HTTP 422.
var ErrTooManyCreditNotes = errors.New("creditnote: the invoice already carries the most credit notes allowed")

// CheckCreditNoteCount returns [ErrTooManyCreditNotes] when existing already holds
// [MaxCreditNotesPerInvoice] credit notes.
func CheckCreditNoteCount(existing []*CreditNote) error {
	n := 0
	for _, c := range standing(existing) {
		if c.Kind() == invoicenumber.KindCreditNote {
			n++
		}
	}
	if n >= MaxCreditNotesPerInvoice {
		return fmt.Errorf("%w: %d of %d", ErrTooManyCreditNotes, n, MaxCreditNotesPerInvoice)
	}
	return nil
}

// RemainingPaise is what may still be credited against an invoice of
// invoiceTotalPaise that already carries the existing notes; never negative.
func RemainingPaise(invoiceTotalPaise int64, existing []*CreditNote) int64 {
	left := invoiceTotalPaise
	for _, c := range existing {
		left -= c.AmountPaise()
	}
	return max(left, 0)
}

// CheckWithinInvoice returns [ErrExceedsInvoice] when amountPaise would take
// the notes on the invoice past its grand total. Credit notes and the
// cancellation note count together: all of them reverse the same invoice.
func CheckWithinInvoice(invoiceTotalPaise int64, existing []*CreditNote, amountPaise int64) error {
	if remaining := RemainingPaise(invoiceTotalPaise, existing); amountPaise > remaining {
		return fmt.Errorf("%w: %d paise requested, %d paise of %d still creditable",
			ErrExceedsInvoice, amountPaise, remaining, invoiceTotalPaise)
	}
	return nil
}

// ID is a UUIDv7.
type ID string

// IsZero reports whether id is unset.
func (id ID) IsZero() bool { return id == "" }

// String returns the underlying UUID string.
func (id ID) String() string { return string(id) }

// CreditNote is the aggregate root. Append-only.
type CreditNote struct {
	id                 ID
	tenantID           tenancy.ID
	invoiceID          invoice.ID
	openingID          openingreceivable.ID
	reversesID         ID // set on a debit note only
	number             invoicenumber.Number
	kind               invoicenumber.Kind // credit_note OR cancellation_note
	reason             string
	credit             Credit
	issuedAt           time.Time
	issuedByMembership memberid.ID
	parties            invoice.Parties
	restock            *Restock
}

// NewInput is the ctor input.
type NewInput struct {
	ID       ID
	TenantID tenancy.ID
	// InvoiceID and OpeningReceivableID: exactly one is set; an opening bill takes a credit note only.
	InvoiceID           invoice.ID
	OpeningReceivableID openingreceivable.ID
	ReversesID          ID
	Number              invoicenumber.Number
	Kind                invoicenumber.Kind // KindCreditNote or KindCancellationNote
	Reason              string
	// Credit is the note's money by line and head, worked out against the invoice by [Price] (GOR-I6).
	Credit             Credit
	IssuedAt           time.Time
	IssuedByMembership memberid.ID
	// Parties are what a note against an opening bill prints of the company and the customer, as recorded now; a
	// note against an invoice prints the invoice's.
	Parties invoice.Parties
}

// New constructs a CreditNote. Validates every invariant.
func New(in NewInput) (*CreditNote, error) {
	if in.ID.IsZero() {
		return nil, fmt.Errorf("%w: id required", ErrInvalid)
	}
	if in.TenantID == "" {
		return nil, fmt.Errorf("%w: tenant_id required", ErrInvalid)
	}
	if (in.InvoiceID == "") == (in.OpeningReceivableID == "") {
		return nil, fmt.Errorf("%w: exactly one of invoice_id and opening_receivable_id required", ErrInvalid)
	}
	if in.OpeningReceivableID != "" && in.Kind != invoicenumber.KindCreditNote {
		return nil, fmt.Errorf("%w: an opening bill takes a credit note", ErrInvalid)
	}
	if in.Number.IsZero() {
		return nil, fmt.Errorf("%w: number required (allocate via invoicenumber.Allocator)", ErrInvalid)
	}
	if in.Kind != invoicenumber.KindCreditNote && in.Kind != invoicenumber.KindCancellationNote {
		return nil, fmt.Errorf("%w: kind must be credit_note or cancellation_note (got %s)",
			ErrInvalid, in.Kind)
	}
	if in.Number.Kind() != in.Kind {
		return nil, fmt.Errorf("%w: number.kind (%s) must match Kind (%s)",
			ErrInvalid, in.Number.Kind(), in.Kind)
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		return nil, fmt.Errorf("%w: reason required", ErrInvalid)
	}
	if err := textlimit.Chars("reason", reason, MaxReasonChars); err != nil { // DB CHECK length() BETWEEN 1 AND 1000
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := checkCredit(in.Credit); err != nil {
		return nil, err
	}
	if in.IssuedAt.IsZero() {
		return nil, fmt.Errorf("%w: issued_at required", ErrInvalid)
	}
	if in.IssuedByMembership == "" {
		return nil, fmt.Errorf("%w: issued_by_membership required", ErrInvalid)
	}
	var restock *Restock
	if slices.ContainsFunc(in.Credit.Lines, func(l Line) bool { return len(l.Returns) > 0 }) {
		restock = NewRestock(in.IssuedAt)
	}
	return &CreditNote{
		restock:            restock,
		id:                 in.ID,
		tenantID:           in.TenantID,
		invoiceID:          in.InvoiceID,
		openingID:          in.OpeningReceivableID,
		number:             in.Number,
		kind:               in.Kind,
		reason:             reason,
		credit:             cloneCredit(in.Credit),
		issuedAt:           in.IssuedAt,
		issuedByMembership: in.IssuedByMembership,
		parties:            in.Parties,
	}, nil
}

// cloneCredit copies the lines so the aggregate never shares a slice with its caller.
func cloneCredit(c Credit) Credit {
	c.Lines = cloneLines(c.Lines)
	return c
}

func cloneLines(lines []Line) []Line {
	out := append([]Line(nil), lines...)
	for i := range out {
		out[i].Returns = append([]Return(nil), out[i].Returns...)
	}
	return out
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID                  ID
	TenantID            tenancy.ID
	InvoiceID           invoice.ID
	OpeningReceivableID openingreceivable.ID
	ReversesID          ID
	Number              invoicenumber.Number
	Kind                invoicenumber.Kind
	Reason              string
	Credit              Credit
	IssuedAt            time.Time
	IssuedByMembership  memberid.ID
	Parties             invoice.Parties
	Restock             *Restock
}

// UnmarshalFromDB rehydrates the aggregate without re-validating.
func UnmarshalFromDB(s Snapshot) *CreditNote {
	return &CreditNote{
		id:                 s.ID,
		tenantID:           s.TenantID,
		invoiceID:          s.InvoiceID,
		openingID:          s.OpeningReceivableID,
		reversesID:         s.ReversesID,
		number:             s.Number,
		kind:               s.Kind,
		reason:             s.Reason,
		credit:             cloneCredit(s.Credit),
		issuedAt:           s.IssuedAt,
		issuedByMembership: s.IssuedByMembership,
		parties:            s.Parties,
		restock:            s.Restock,
	}
}

// ----- Getters --------------------------------------------------------------

// ID returns the aggregate identity.
func (c *CreditNote) ID() ID { return c.id }

// TenantID returns the owning tenant.
func (c *CreditNote) TenantID() tenancy.ID { return c.tenantID }

// InvoiceID returns the source invoice, "" for a note against an opening bill.
func (c *CreditNote) InvoiceID() invoice.ID { return c.invoiceID }

// OpeningReceivableID returns the source opening bill, "" for a note against an invoice.
func (c *CreditNote) OpeningReceivableID() openingreceivable.ID { return c.openingID }

// ReversesID is the credit note a debit note takes back, "" on any other note.
func (c *CreditNote) ReversesID() ID { return c.reversesID }

// Number returns the gapless display number.
func (c *CreditNote) Number() invoicenumber.Number { return c.number }

// Kind returns the discriminator (credit_note OR cancellation_note).
func (c *CreditNote) Kind() invoicenumber.Kind { return c.kind }

// Parties are the company and the customer of a note against an opening bill; zero for a note against an invoice.
func (c *CreditNote) Parties() invoice.Parties { return c.parties }

// Restock is the return of goods this note waits on, nil when it takes nothing back.
func (c *CreditNote) Restock() *Restock { return c.restock }

// Reason returns the operator-supplied reason.
func (c *CreditNote) Reason() string { return c.reason }

// AmountPaise returns the reversal amount: taxable value + tax + round-off.
func (c *CreditNote) AmountPaise() int64 { return c.credit.AmountPaise }

// TaxablePaise returns the taxable value credited, before tax.
func (c *CreditNote) TaxablePaise() int64 { return c.credit.TaxablePaise }

// Tax returns the tax credited, by head.
func (c *CreditNote) Tax() quotation.Tax { return c.credit.Tax }

// RoundOffPaise returns the round-off credited (non-zero only on the note that closes the invoice).
func (c *CreditNote) RoundOffPaise() int64 { return c.credit.RoundOffPaise }

// Lines returns a copy of the credited lines.
func (c *CreditNote) Lines() []Line { return cloneLines(c.credit.Lines) }

// IssuedAt returns the issue timestamp.
func (c *CreditNote) IssuedAt() time.Time { return c.issuedAt }

// IssuedByMembership returns the actor.
func (c *CreditNote) IssuedByMembership() memberid.ID { return c.issuedByMembership }
