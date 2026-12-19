// Package documentnumber is the human number of a quotation or a sales order (LB-8): QT-0935,
// SO-1042. One counter per (company, kind), allocated inside the transaction that creates the
// document, so a rolled-back create gives its number back and the sequence of a company never has
// a hole.
//
// Why gap-free, though no tax rule asks it of an order: a person quoting a number over the phone
// ("SO-1042") and an auditor counting documents both trust a sequence with no holes, and the
// allocation costs one row lock held for the length of the create transaction. The statutory
// documents (tax invoice, credit note) have their own per-financial-year counters in
// [invoicenumber]; these are per company and never reset, because an order is not a fiscal
// document and a number that restarts each April would collide in the customer's own records.
package documentnumber

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrInvalid is the sentinel for a document number that cannot be issued (an unknown kind).
var ErrInvalid = errors.New("documentnumber: invalid")

// Kind is the document class; each kind has its own counter per company.
type Kind string

// Wire-stable values matching the CHECK constraint of orders.document_number_sequences.kind.
const (
	KindQuotation  Kind = "quotation"
	KindSalesOrder Kind = "sales_order"
	// KindWriteOff numbers the non-GST write-off vouchers (WO-0001); never a fiscal series.
	KindWriteOff Kind = "write_off"
	// KindDepositSlip numbers a bank deposit slip (DS-0001).
	KindDepositSlip Kind = "deposit_slip"
	// KindReceipt numbers a customer receipt (RCT-0001).
	KindReceipt Kind = "receipt"
	// KindRefund numbers an advance refund (RFD-0001).
	KindRefund Kind = "refund"
)

// String returns the wire form.
func (k Kind) String() string { return string(k) }

// IsValid reports whether k is a known kind.
func (k Kind) IsValid() bool {
	switch k {
	case KindQuotation, KindSalesOrder, KindWriteOff, KindDepositSlip, KindReceipt, KindRefund:
		return true
	}
	return false
}

// Prefix is the short display prefix: QT for a quotation, SO for a sales order, WO for a write-off,
// DS for a deposit slip, RCT for a receipt, RFD for an advance refund.
func (k Kind) Prefix() string {
	switch k {
	case KindQuotation:
		return "QT"
	case KindSalesOrder:
		return "SO"
	case KindWriteOff:
		return "WO"
	case KindDepositSlip:
		return "DS"
	case KindReceipt:
		return "RCT"
	case KindRefund:
		return "RFD"
	}
	return ""
}

// minDigits is the zero-padded width of the number; a company past 9,999 documents of a kind just
// gets a longer number, never a collision.
const minDigits = 4

// Format renders the display number of the seq-th document of kind: QT-0935, SO-12345.
func Format(k Kind, seq int64) string {
	return fmt.Sprintf("%s-%0*d", k.Prefix(), minDigits, seq)
}

// maxParsedDigits bounds the digits [Parse] reads, far past any counter a company reaches.
const maxParsedDigits = 12

// Parse reads a typed document number of kind: SO-1042, so-1042, 1042. ok is false when text is not that shape.
func Parse(k Kind, text string) (seq int64, ok bool) {
	s := strings.TrimSpace(text)
	if p := k.Prefix(); p != "" && len(s) >= len(p) && strings.EqualFold(s[:len(p)], p) {
		s = strings.TrimPrefix(s[len(p):], "-")
	}
	if s == "" || len(s) > maxParsedDigits || strings.TrimLeft(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// Allocator hands out the next number of a (company, kind) counter. The adapter increments the row
// inside the transaction carried by ctx (pg.TxFromContext), so the allocation commits or rolls back
// with the document; called outside a transaction it fails rather than leak a number.
type Allocator interface {
	// Allocate returns the next sequence value (1 for the first document of the kind).
	Allocate(ctx context.Context, tenantID tenant.ID, kind Kind) (int64, error)
}
