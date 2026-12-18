// Package donotcontact defines the do-not-contact register: the mark a person's phone number carries.
//
// The mark is the person's request about their phone, so it belongs to the number and not to any one contact or lead: every
// contact and every lead that holds the number obeys it, whatever its state, and a contact created or edited onto the number
// later obeys it too. The register is keyed by the canonical mobile number (one aggregate per number) and is the only place the
// mark is written; a contact's read shows it from here, and the lead of a number follows it through the events it records.
//
// Every change moves the register's version up by one. The events carry the version, so a consumer that applies a change only
// when its version is newer is safe against late, repeated and out-of-order delivery.
package donotcontact

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// ErrInvalid is wrapped and returned on invariant violation.
var ErrInvalid = errors.New("donotcontact: invalid")

// ID keys the register: the canonical mobile number (+91 and ten digits).
type ID string

// String returns the number.
func (i ID) String() string { return string(i) }

// maxReason bounds the reason staff give.
const maxReason = 500

// Number is the aggregate: one mobile number's mark. A number that was never marked is off at version 0 and has no stored row
// until its first change.
type Number struct {
	id      ID
	on      bool
	reason  string
	version int64
	by      unverifiedcontact.MembershipID
	at      time.Time

	events []Event
}

// New returns the register entry of a number that was never marked: off, version 0.
func New(id ID) (*Number, error) {
	if strings.TrimSpace(id.String()) == "" {
		return nil, fmt.Errorf("%w: mobile required", ErrInvalid)
	}
	return &Number{id: id}, nil
}

// Snapshot is the persistence-layer DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID      ID
	On      bool
	Reason  string
	Version int64
	By      unverifiedcontact.MembershipID
	At      time.Time
}

// UnmarshalFromDB rehydrates an entry without re-validating (trusted-storage path).
func UnmarshalFromDB(s Snapshot) *Number {
	return &Number{id: s.ID, on: s.On, reason: s.Reason, version: s.Version, by: s.By, at: s.At}
}

// ID returns the canonical number the entry is keyed by.
func (n *Number) ID() ID { return n.id }

// On reports whether the number carries the mark.
func (n *Number) On() bool { return n.on }

// Reason returns the reason of the last change; empty for a number never marked.
func (n *Number) Reason() string { return n.reason }

// Version returns how many times the mark changed; 0 for a number never marked.
func (n *Number) Version() int64 { return n.version }

// By returns who made the last change.
func (n *Number) By() unverifiedcontact.MembershipID { return n.by }

// At returns when the last change was made; zero for a number never marked.
func (n *Number) At() time.Time { return n.at }

// Change turns the mark on or off with the reason staff gave (1 to 500 characters), through the contact staff were looking at.
// Setting the mark the number already has changes nothing and records nothing (it answers false). A change moves the version up
// by one and records the event. Turning the mark off does not undo anything it caused.
func (n *Number) Change(on bool, reason string, by unverifiedcontact.MembershipID, via unverifiedcontact.ID, now time.Time) (changed bool, err error) {
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > maxReason {
		return false, fmt.Errorf("%w: a reason of 1 to %d characters is required", ErrInvalid, maxReason)
	}
	if _, err := uuid.Parse(by.String()); err != nil {
		return false, fmt.Errorf("%w: by is not a valid uuid", ErrInvalid)
	}
	if now.IsZero() {
		return false, fmt.Errorf("%w: now required", ErrInvalid)
	}
	if n.on == on {
		return false, nil
	}
	n.on, n.reason, n.by, n.at = on, reason, by, now
	n.version++
	n.events = append(n.events, ChangedEvent{Mobile: n.id.String(), On: on, Reason: reason, By: by, At: now, Version: n.version, ViaContactID: via})
	return true, nil
}

// PullEvents drains and returns the recorded events; the repository calls it once per persist, in the same transaction.
func (n *Number) PullEvents() []Event {
	if len(n.events) == 0 {
		return nil
	}
	out := n.events
	n.events = nil
	return out
}

// Event is the sealed marker interface for register events.
type Event interface{ isDoNotContactEvent() }

// ChangedEvent fires when the mark is turned on or off. Version is the register's version after the change: the lead of the
// number applies the event only when it is newer than the last one it applied.
type ChangedEvent struct {
	Mobile       string
	On           bool
	Reason       string
	By           unverifiedcontact.MembershipID
	At           time.Time
	Version      int64
	ViaContactID unverifiedcontact.ID
}

func (ChangedEvent) isDoNotContactEvent() {}
