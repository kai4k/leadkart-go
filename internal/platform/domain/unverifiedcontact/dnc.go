package unverifiedcontact

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrDoNotContact is returned by an action that would contact the person (start a call, verify, put on callback) while the
// contact is marked do-not-contact.
var ErrDoNotContact = errors.New("unverifiedcontact: do not contact")

// maxDoNotContactReason bounds the reason staff give.
const maxDoNotContactReason = 500

// DoNotContact is the contact's do-not-contact mark: whether it is on, why, and who set it and when. The zero value is off.
type DoNotContact struct {
	On     bool
	Reason string
	SetAt  time.Time
	SetBy  MembershipID
}

// DoNotContact returns the contact's mark.
func (c *UnverifiedContact) DoNotContact() DoNotContact { return c.dnc }

// ChangeDoNotContact turns the do-not-contact mark on or off with the reason staff gave (1 to 500 characters), in any state:
// a verified contact has a lead, and the mark is what takes the lead off the marketplace. Setting the mark it already has
// changes nothing and records nothing. Turning it off does not undo anything it caused.
func (c *UnverifiedContact) ChangeDoNotContact(on bool, reason string, by MembershipID, now time.Time) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > maxDoNotContactReason {
		return fmt.Errorf("%w: a reason of 1 to %d characters is required", ErrInvalid, maxDoNotContactReason)
	}
	if err := validateUUID("by", by.String()); err != nil {
		return err
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	if c.dnc.On == on {
		return nil
	}
	c.dnc = DoNotContact{On: on, Reason: reason, SetAt: now, SetBy: by}
	c.recordEvent(DoNotContactSetEvent{ContactID: c.id, PlatformLeadID: c.platformLeadID, On: on, Reason: reason, By: by, At: now})
	return nil
}

// refuseIfDoNotContact is the guard of every action that contacts the person.
func (c *UnverifiedContact) refuseIfDoNotContact(what string) error {
	if c.dnc.On {
		return fmt.Errorf("%w: cannot %s", ErrDoNotContact, what)
	}
	return nil
}

// DoNotContactSetEvent fires when the mark is turned on or off. PlatformLeadID is the contact's lead, empty while it has none.
type DoNotContactSetEvent struct {
	ContactID      ID
	PlatformLeadID string
	On             bool
	Reason         string
	By             MembershipID
	At             time.Time
}

func (DoNotContactSetEvent) isUnverifiedContactEvent() {}

// RefuseCall answers [ErrDoNotContact] while the contact is marked, in any state: logging a call is a contact with the person,
// whether or not it moves the contact on.
func (c *UnverifiedContact) RefuseCall() error { return c.refuseIfDoNotContact("log a call") }
