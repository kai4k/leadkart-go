package creditnote

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// A credit note entered wrongly is reversed by a customer debit note (CGST Act s.34(3)): the note stays, and the
// debit note carries the same lines with every amount negated, so sums over a bill's notes come out right.

// ErrNotReversible refuses the reversal of anything but a credit note: a cancelled order stays cancelled.
var ErrNotReversible = errors.New("creditnote: only a credit note can be reversed")

// ErrAlreadyReversed refuses a second debit note against one credit note.
var ErrAlreadyReversed = errors.New("creditnote: the credit note is already reversed")

// ReversalInput is what a debit note adds to the credit note it reverses.
type ReversalInput struct {
	ID                 ID
	Number             invoicenumber.Number
	Reason             string
	IssuedAt           time.Time
	IssuedByMembership memberid.ID
}

// CheckReversalReason is why a note is taken back, trimmed, or [ErrInvalid]: blank or past [MaxReasonChars].
func CheckReversalReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "", fmt.Errorf("%w: reason required", ErrInvalid)
	}
	if err := textlimit.Chars("reason", reason, MaxReasonChars); err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return reason, nil
}

// NewReversal makes the debit note that takes original back.
func NewReversal(original *CreditNote, in ReversalInput) (*CreditNote, error) {
	if original.kind != invoicenumber.KindCreditNote {
		return nil, ErrNotReversible
	}
	reason, err := CheckReversalReason(in.Reason)
	switch {
	case err != nil:
		return nil, err
	case in.ID.IsZero(), in.IssuedAt.IsZero(), in.IssuedByMembership == "":
		return nil, fmt.Errorf("%w: id, issued_at and issued_by_membership required", ErrInvalid)
	case in.Number.Kind() != invoicenumber.KindDebitNote:
		return nil, fmt.Errorf("%w: a reversal is numbered as a debit note", ErrInvalid)
	}
	negate := func(t quotation.Tax) quotation.Tax { return quotation.Tax{CGST: -t.CGST, SGST: -t.SGST, IGST: -t.IGST} }
	lines := original.Lines()
	for i := range lines {
		l := &lines[i]
		l.TaxablePaise, l.Tax, l.Units, l.BilledUnits, l.Returns = -l.TaxablePaise, negate(l.Tax), -l.Units, -l.BilledUnits, nil
	}
	c := original.credit
	return &CreditNote{
		id: in.ID, tenantID: original.tenantID, invoiceID: original.invoiceID, openingID: original.openingID,
		reversesID: original.id, number: in.Number, kind: invoicenumber.KindDebitNote, reason: reason,
		credit:   Credit{Lines: lines, TaxablePaise: -c.TaxablePaise, Tax: negate(c.Tax), RoundOffPaise: -c.RoundOffPaise, AmountPaise: -c.AmountPaise},
		issuedAt: in.IssuedAt, issuedByMembership: in.IssuedByMembership, parties: original.parties,
	}, nil
}

// IsReversed reports whether notes holds the debit note of id.
func IsReversed(notes []*CreditNote, id ID) bool {
	return slices.ContainsFunc(notes, func(c *CreditNote) bool { return c.reversesID == id })
}

// standing leaves out the reversed notes and their debit notes: what they returned and counted is undone.
func standing(notes []*CreditNote) []*CreditNote {
	return slices.DeleteFunc(slices.Clone(notes), func(c *CreditNote) bool {
		return c.reversesID != "" || IsReversed(notes, c.id)
	})
}
