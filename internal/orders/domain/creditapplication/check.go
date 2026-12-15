package creditapplication

import (
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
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
}

// CheckLines refuses lines that cannot be applied from src on appliedOn, against balances read under the same
// lock. The first refusal wins, in this order:
//
//  1. the source is of the batch's customer, party ([ErrNotSameParty]; a blank party matches nothing);
//  2. appliedOn is not before the source's date ([ErrAppliedBeforeDocument]);
//  3. per line, in order: the target is of that customer (a [settlement.LineError] on "target_id" of
//     [ErrNotSameParty]); is open, an invoice or opening that owes at least 1 paisa and no on-account opening
//     ([ErrTargetNotOpen]); is not dated after appliedOn ([ErrAppliedBeforeDocument]); owes at least the line's
//     amount (a LineError on "amount_paise" of [ErrExceedsOutstanding]);
//  4. the lines' sum is within the source's credit ([ErrExceedsCredit]).
//
// A target missing from balances is a LineError on "target_id" of [ErrNotFound] (the caller normally answers it
// before this check). The line-shaped refusals are *settlement.LineError values wrapping the sentinel, so the
// port reports them as errors["applications[i].<field>"]; the rest are the sentinels wrapped with detail.
func CheckLines(src Source, party string, balances map[DocRef]Balance, lines []Line, appliedOn time.Time) error {
	if party == "" || src.PartyID != party {
		return fmt.Errorf("%w: the source %s %s is of customer %q, the batch of %q", ErrNotSameParty, src.Kind, src.ID, src.PartyID, party)
	}
	on := fieldcheck.CalendarDate(appliedOn)
	if on.Before(fieldcheck.CalendarDate(src.DocumentDate)) {
		return fmt.Errorf("%w: %s is dated %s", ErrAppliedBeforeDocument, src.ID, fieldcheck.CalendarDate(src.DocumentDate).Format(time.DateOnly))
	}
	var sum int64
	for i, l := range lines {
		b, ok := balances[DocRef{Kind: l.TargetKind, ID: l.TargetID}]
		switch {
		case !ok:
			return &settlement.LineError{Index: i, Field: "target_id", Err: ErrNotFound}
		case b.PartyID != party:
			return &settlement.LineError{Index: i, Field: "target_id", Err: ErrNotSameParty}
		case b.OutstandingPaise < 1 || b.OnAccount:
			return &settlement.LineError{Index: i, Field: "target_id", Err: ErrTargetNotOpen}
		case on.Before(fieldcheck.CalendarDate(b.DocumentDate)):
			return &settlement.LineError{Index: i, Field: "target_id", Err: ErrAppliedBeforeDocument}
		case l.AmountPaise > b.OutstandingPaise:
			return &settlement.LineError{Index: i, Field: "amount_paise", Err: ErrExceedsOutstanding}
		}
		sum += l.AmountPaise
	}
	if sum > src.CreditPaise {
		return fmt.Errorf("%w: %d asked, %d held", ErrExceedsCredit, sum, src.CreditPaise)
	}
	return nil
}
