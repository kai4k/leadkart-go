package receipteffect

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
)

// The bounds of a dismissal's reason, in characters (the CHECK of orders.receipt_effect_dismissals.reason).
const (
	MinDismissReasonChars = 10
	MaxDismissReasonChars = 500
)

// ErrNothingToDismiss — the step has no failed notice to dismiss: it applied, or its notice was dismissed already (409
// not_pending).
var ErrNothingToDismiss = errors.New("receipteffect: nothing to dismiss")

// ErrAlreadyDismissed — the (tenant, receipt) key of the dismissals is taken: another request dismissed the notice first.
var ErrAlreadyDismissed = errors.New("receipteffect: already dismissed")

// Dismissal is a person's word that they saw a failed order step and acted on the order themselves: who, when and why. It is
// written once; the failed outcome it belongs to is never changed or deleted. The order read stops listing a dismissed
// notice; the receipt's own history still shows both.
type Dismissal struct {
	receiptID ID
	tenantID  tenant.ID
	at        time.Time
	by        creditapplication.Author
	reason    string
}

// DismissInput is the input of [Dismiss].
type DismissInput struct {
	// By is who dismisses: the member, or LeadKart's operator person inside the company's operator scope. Exactly one.
	By creditapplication.Author
	// Reason is why, 10 to 500 characters once trimmed.
	Reason string
	At     time.Time
}

// Dismiss is e's failed notice dismissed: [ErrNothingToDismiss] for a step that applied or was dismissed already,
// [ErrInvalid] for a reason outside 10 to 500 characters, an author that is not exactly one uuid, or no time. The time is
// kept to the microsecond, as stored.
func Dismiss(e *Effect, in DismissInput) (Dismissal, error) {
	if e.status != Failed || e.dismissal != nil {
		return Dismissal{}, ErrNothingToDismiss
	}
	reason := strings.TrimSpace(in.Reason)
	if n := utf8.RuneCountInString(reason); n < MinDismissReasonChars || n > MaxDismissReasonChars {
		return Dismissal{}, fmt.Errorf("%w: reason is %d to %d characters", ErrInvalid, MinDismissReasonChars, MaxDismissReasonChars)
	}
	if err := in.By.Check(ErrInvalid); err != nil {
		return Dismissal{}, err
	}
	if in.At.IsZero() {
		return Dismissal{}, fmt.Errorf("%w: dismissed_at required", ErrInvalid)
	}
	return Dismissal{receiptID: e.receiptID, tenantID: e.tenantID, at: in.At.UTC().Truncate(time.Microsecond), by: in.By, reason: reason}, nil
}

// DismissalSnapshot is the persistence DTO consumed by [UnmarshalDismissal].
type DismissalSnapshot struct {
	ReceiptID ID
	TenantID  tenant.ID
	At        time.Time
	By        creditapplication.Author
	Reason    string
}

// UnmarshalDismissal rehydrates without validating.
func UnmarshalDismissal(s DismissalSnapshot) Dismissal {
	return Dismissal{receiptID: s.ReceiptID, tenantID: s.TenantID, at: s.At, by: s.By, reason: s.Reason}
}

// ReceiptID returns the receipt whose failed step was dismissed.
func (d Dismissal) ReceiptID() ID { return d.receiptID }

// TenantID returns the company.
func (d Dismissal) TenantID() tenant.ID { return d.tenantID }

// At returns when it was dismissed.
func (d Dismissal) At() time.Time { return d.at }

// By returns who dismissed it: the member, or the operator person.
func (d Dismissal) By() creditapplication.Author { return d.by }

// Reason returns why.
func (d Dismissal) Reason() string { return d.reason }
