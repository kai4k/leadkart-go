package unverifiedcontact

import (
	"context"
	"errors"
	"time"
)

// HolderKind says what holds a mobile number: another contact in the queue, or a lead on the marketplace.
type HolderKind string

// The two kinds of holder.
const (
	HolderContact HolderKind = "contact"
	HolderLead    HolderKind = "lead"
)

// Holder is who already holds a mobile number: its kind and id, the state (a contact's lifecycle state, a lead's listing
// state) and when it came to be.
type Holder struct {
	Kind  HolderKind
	ID    string
	State string
	At    time.Time
}

// ErrDuplicate is returned when a mobile number is already held by a live contact (new, in call, busy or verified) or by a lead.
// [DuplicateError] carries the holder.
var ErrDuplicate = errors.New("unverifiedcontact: mobile already held")

// DuplicateError names the holder of a mobile number staff tried to register or edit onto. It is [ErrDuplicate].
type DuplicateError struct{ Holder Holder }

// Error implements error.
func (e *DuplicateError) Error() string {
	return "unverifiedcontact: mobile already held by a " + string(e.Holder.Kind) + " " + e.Holder.ID
}

// Is makes the error answer [ErrDuplicate].
func (e *DuplicateError) Is(target error) bool { return target == ErrDuplicate }

// MobileClaimer answers who holds a mobile number. A writer that registers or changes a mobile calls Claim first, in its
// transaction: Claim serialises every writer of the same number until that transaction ends, so the check and the write
// are one step and two writers of one number cannot both pass.
type MobileClaimer interface {
	// Claim locks the number for the transaction in ctx and refuses it with [ErrDoNotContact] while any contact that holds the
	// number (of any state, other than except) carries the do-not-contact mark: the mark is the person's request about their phone and
	// follows the number past a rejection. Otherwise it answers the live holder (a contact in new, in call, busy or verified, or a
	// lead) other than the contact except (empty for a contact not yet stored), or nil when the number is free; and whether
	// a rejected contact held it before (a warning for staff, never a refusal).
	Claim(ctx context.Context, mobileE164 string, except ID) (live *Holder, previouslyRejected bool, err error)
}
