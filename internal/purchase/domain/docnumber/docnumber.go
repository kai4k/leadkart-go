// Package docnumber is the human number of a Purchase document: PO-0001, GRN-0001, PB-0001,
// PAY-0001, DN-0001, JW-0001. One counter per (company, kind), allocated inside the transaction that
// creates the document, so a rolled-back create gives its number back and the sequence of a company
// never has a hole (the same rule as the Orders documents).
package docnumber

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrInvalid is the sentinel for a number that cannot be issued (an unknown kind).
var ErrInvalid = errors.New("docnumber: invalid")

// Kind is the document class; each kind has its own counter per company.
type Kind string

// Wire-stable values matching the CHECK constraint of purchase.document_counters.kind.
const (
	KindPurchaseOrder Kind = "purchase_order"
	KindGoodsReceipt  Kind = "goods_receipt"
	KindBill          Kind = "bill"
	KindPayment       Kind = "payment"
	KindDebitNote     Kind = "debit_note"
	KindJobWork       Kind = "job_work"
)

// String returns the wire form.
func (k Kind) String() string { return string(k) }

// IsValid reports whether k is a known kind.
func (k Kind) IsValid() bool { return k.Prefix() != "" }

// Prefix is the short display prefix.
func (k Kind) Prefix() string {
	switch k {
	case KindPurchaseOrder:
		return "PO"
	case KindGoodsReceipt:
		return "GRN"
	case KindBill:
		return "PB"
	case KindPayment:
		return "PAY"
	case KindDebitNote:
		return "DN"
	case KindJobWork:
		return "JW"
	}
	return ""
}

// minDigits is the zero-padded width of the number; a company past 9,999 documents of a kind just
// gets a longer number, never a collision.
const minDigits = 4

// Format renders the display number of the seq-th document of kind: PO-0042, GRN-12345.
func Format(k Kind, seq int64) string {
	return fmt.Sprintf("%s-%0*d", k.Prefix(), minDigits, seq)
}

// maxParsedDigits bounds a typed number (twelve digits is far past any company's documents).
const maxParsedDigits = 12

// Parse reads a document number of kind k as people type it: the printed form (PO-0012), without the
// dash or the leading zeros, in any case (po12), or the bare number (12). ok is false for text that is
// not one (another kind's prefix, letters, zero, too many digits).
func Parse(k Kind, text string) (seq int64, ok bool) {
	s := strings.TrimSpace(text)
	if p := k.Prefix(); p != "" && len(s) >= len(p) && strings.EqualFold(s[:len(p)], p) {
		s = strings.TrimPrefix(s[len(p):], "-")
	}
	if s == "" || len(s) > maxParsedDigits {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// Allocator hands out the next number of a (company, kind) counter. The adapter increments the row
// inside the transaction carried by ctx, so the allocation commits or rolls back with the document;
// called outside a transaction it fails rather than leak a number.
type Allocator interface {
	// Allocate returns the next sequence value (1 for the first document of the kind). actor is the
	// member whose document asks: the counter keeps the author of the first one.
	Allocate(ctx context.Context, tenantID tenant.ID, actor membership.ID, kind Kind) (int64, error)
}
