package unverifiedcontact

import (
	"errors"
	"fmt"
	"time"
)

// ErrDoNotContact is returned by an action that would contact the person (start a call, verify, put on callback) while the
// contact's number carries the do-not-contact mark.
var ErrDoNotContact = errors.New("unverifiedcontact: do not contact")

// DoNotContact is the mark the contact's number carries: whether it is on, why, who set it and when, and the register's version
// the reading was taken at. The mark belongs to the number (the platform's do-not-contact register is its only holder); a
// contact shows it as the repository read it, under the number's lock when the contact is loaded for a write. The zero value is
// off.
type DoNotContact struct {
	On      bool
	Reason  string
	SetAt   time.Time
	SetBy   MembershipID
	Version int64
}

// DoNotContact returns the mark the contact's number carried when the contact was loaded.
func (c *UnverifiedContact) DoNotContact() DoNotContact { return c.dnc }

// SeeDoNotContact sets the mark the contact shows. The repository calls it when it loads the contact, with the register's entry of
// the contact's number; nothing else may, because the contact holds no mark of its own.
func (c *UnverifiedContact) SeeDoNotContact(d DoNotContact) { c.dnc = d }

// refuseIfDoNotContact is the guard of every action that contacts the person.
func (c *UnverifiedContact) refuseIfDoNotContact(what string) error {
	if c.dnc.On {
		return fmt.Errorf("%w: cannot %s", ErrDoNotContact, what)
	}
	return nil
}

// RefuseCall answers [ErrDoNotContact] while the number carries the mark, in any state: logging a call is a contact with the
// person, whether or not it moves the contact on.
func (c *UnverifiedContact) RefuseCall() error { return c.refuseIfDoNotContact("log a call") }
