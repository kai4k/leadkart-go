package creditapplication

import (
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// Source is the document holding the credit a write sets against targets, as the caller read it under the
// customer's money lock.
type Source struct {
	Kind SourceKind
	ID   string
	// PartyID is the customer lead the credit belongs to; it must be the batch's party.
	PartyID string
	// DocumentDate is the source's date: a receipt's received_on, an opening's bill_date, an invoice's business
	// day of issued_at.
	DocumentDate time.Time
	// CreditPaise is the credit the source holds now (a receipt's on account, a receivable's -outstanding).
	CreditPaise int64
	// NoCredit is why the source holds no credit to apply at all, or nil: [ErrSourceNotCredit] (a receipt cancelled,
	// pending or held for an order; a receivable not below zero), or the caller's own refusal of the same rank (an
	// invoice whose receivable is still opening).
	NoCredit error
}

// CheckLines refuses lines that cannot be applied from src on appliedOn, against balances read under the same
// lock. The first refusal wins, in this order (one contract with the supplier's credit: the source's refusals
// first, then each line in request order):
//
//  1. the source is of the batch's customer, party ([ErrNotSameParty]; a blank party matches nothing);
//  2. appliedOn is not before the source's date ([ErrAppliedBeforeDocument]);
//  3. the source holds credit at all (src.NoCredit);
//  4. the lines' sum is within the source's credit ([ErrExceedsCredit]);
//  5. per line, in order: the target is there (a [settlement.LineError] on "target_id" of [ErrNotFound]); is of
//     that customer ([ErrNotSameParty]); has its receivable (an invoice still opening is [receivable.ErrOpening]);
//     is open, an invoice or opening that owes at least 1 paisa, no on-account opening and no invoice of a cancelled
//     order ([ErrTargetNotOpen]); is not dated after appliedOn ([ErrAppliedBeforeDocument]); owes at least the line's
//     amount (a LineError on "amount_paise" of [ErrExceedsOutstanding]).
//
// The line-shaped refusals are *settlement.LineError values wrapping the sentinel, so the port reports them as
// errors["applications[i].<field>"]; the rest are the sentinels wrapped with detail. No refusal names another
// customer or a document's id: the caller may not be allowed to see them.
func CheckLines(src Source, party string, balances map[DocRef]Balance, lines []Line, appliedOn time.Time) error {
	if party == "" || src.PartyID != party {
		return fmt.Errorf("%w: the source belongs to another customer", ErrNotSameParty)
	}
	on := fieldcheck.CalendarDate(appliedOn)
	if day := fieldcheck.CalendarDate(src.DocumentDate); on.Before(day) {
		return fmt.Errorf("%w: the source is dated %s", ErrAppliedBeforeDocument, day.Format(time.DateOnly))
	}
	if src.NoCredit != nil {
		return src.NoCredit
	}
	var sum int64
	for _, l := range lines {
		sum += l.AmountPaise
	}
	if sum > src.CreditPaise {
		return fmt.Errorf("%w: %d asked, %d held", ErrExceedsCredit, sum, src.CreditPaise)
	}
	for i, l := range lines {
		b, ok := balances[DocRef{Kind: l.TargetKind, ID: l.TargetID}]
		switch {
		case !ok:
			return &settlement.LineError{Index: i, Field: "target_id", Err: ErrNotFound}
		case b.PartyID != party:
			return &settlement.LineError{Index: i, Field: "target_id", Err: ErrNotSameParty}
		case b.ReceivableOpening:
			return &settlement.LineError{Index: i, Field: "target_id", Err: receivable.ErrOpening}
		case b.OrderSettling:
			return &settlement.LineError{Index: i, Field: "target_id", Err: ErrOrderSettling}
		case b.OutstandingPaise < 1 || b.OnAccount:
			return &settlement.LineError{Index: i, Field: "target_id", Err: ErrTargetNotOpen}
		case on.Before(fieldcheck.CalendarDate(b.DocumentDate)):
			return &settlement.LineError{Index: i, Field: "target_id", Err: ErrAppliedBeforeDocument}
		case l.AmountPaise > b.OutstandingPaise:
			return &settlement.LineError{Index: i, Field: "amount_paise", Err: ErrExceedsOutstanding}
		}
	}
	return nil
}

// CheckNotSettling refuses ([ErrOrderSettling]) when a document of refs is an invoice of an order being settled
// ([Balance.OrderSettling]): the reversal of an application in or out of it, or its use as a source, waits for the
// settlement. balances is read under the customer's money lock; a ref absent from it passes (the caller's own reads
// answer a document that is not there).
func CheckNotSettling(balances map[DocRef]Balance, refs []DocRef) error {
	for _, ref := range refs {
		if balances[ref].OrderSettling {
			return fmt.Errorf("%w: %s %s", ErrOrderSettling, ref.Kind, ref.ID)
		}
	}
	return nil
}

// InvoiceRefs are the invoices the applications are in or out of (a source or a target), one entry per mention: the
// documents an order's pending settlement freezes ([CheckNotSettling]).
func InvoiceRefs(apps []*Application) []DocRef {
	var refs []DocRef
	for _, a := range apps {
		if a.SourceKind() == SourceInvoice {
			refs = append(refs, DocRef{Kind: TargetInvoice, ID: a.SourceID()})
		}
		if a.TargetKind() == TargetInvoice {
			refs = append(refs, DocRef{Kind: TargetInvoice, ID: a.TargetID()})
		}
	}
	return refs
}
