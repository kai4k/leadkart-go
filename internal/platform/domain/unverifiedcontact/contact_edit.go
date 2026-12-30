package unverifiedcontact

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
)

// ErrNotEditable is returned when the contact is no longer in a state staff may edit it in: only a new, an in-call and a
// busy contact are edited; a verified one is a lead already and a rejected one is closed.
var ErrNotEditable = errors.New("unverifiedcontact: not editable")

// Editable reports whether the contact's form may still be edited.
func (c *UnverifiedContact) Editable() bool {
	switch c.state {
	case StateNew, StateInCall, StateBusy:
		return true
	}
	return false
}

// Edit replaces the contact's form with an edited one that was validated whole (leadform.New). It answers whether the mobile
// number changed, which the caller checks for a duplicate before the edit is stored. An edit that changes nothing records
// nothing.
func (c *UnverifiedContact) Edit(form leadform.Form, by MembershipID, now time.Time) (mobileChanged bool, err error) {
	if !c.Editable() {
		return false, fmt.Errorf("%w: a %s contact", ErrNotEditable, c.state)
	}
	if err := validateUUID("by", by.String()); err != nil {
		return false, err
	}
	if now.IsZero() {
		return false, fmt.Errorf("%w: now required", ErrInvalid)
	}
	if c.form.Equal(form) {
		return false, nil
	}
	mobileChanged = c.form.MobileE164() != form.MobileE164()
	if mobileChanged && c.dnc.On {
		// The mark is the person's request about their phone: it belongs to the number, so a marked contact does not move to another
		// number (lift the mark first) and the number does not slip off the mark.
		return false, fmt.Errorf("%w: cannot change the mobile of a contact marked do not contact", ErrDoNotContact)
	}
	c.form = form
	c.recordEvent(EditedEvent{ContactID: c.id, By: by, MobileChanged: mobileChanged, At: now})
	return mobileChanged, nil
}

// EditedEvent fires when staff changed the contact's form.
type EditedEvent struct {
	ContactID     ID
	By            MembershipID
	MobileChanged bool
	At            time.Time
}

func (EditedEvent) isUnverifiedContactEvent() {}
