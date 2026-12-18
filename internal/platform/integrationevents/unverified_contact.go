package integrationevents

import (
	"time"
)

// UnverifiedContactCreatedV1 signals a Lead Agent registered a raw contact in
// the Platform work queue. Platform-scoped. UUIDs are wire-shaped strings per
// ADR 0059. No Slice 1 consumer (reserved for Slice 2 analytics/audit).
type UnverifiedContactCreatedV1 struct {
	platformMarker

	ContactID             string    `json:"contact_id"`
	CreatedAt             time.Time `json:"created_at"`
	CreatedByMembershipID string    `json:"created_by_membership_id"`
	MobileE164            string    `json:"mobile_e164"`
}

// Topic returns the wire alias.
func (UnverifiedContactCreatedV1) Topic() string { return "platform.unverified_contact_created.v1" }

// OccurredAt returns the domain timestamp.
func (e UnverifiedContactCreatedV1) OccurredAt() time.Time { return e.CreatedAt }

var (
	_ Platform = UnverifiedContactCreatedV1{}
	_          = register(UnverifiedContactCreatedV1{})
)

// UnverifiedContactEditedV1 signals staff changed a raw contact's form (the number, the name, the address: any field).
// Platform-scoped. It carries who and when, never the values, so it holds no personal data.
type UnverifiedContactEditedV1 struct {
	platformMarker

	ContactID      string    `json:"contact_id"`
	ByMembershipID string    `json:"by_membership_id"`
	MobileChanged  bool      `json:"mobile_changed"`
	OccurredAtUTC  time.Time `json:"occurred_at_utc"`
}

// Topic returns the wire alias.
func (UnverifiedContactEditedV1) Topic() string { return "platform.unverified_contact_edited.v1" }

// OccurredAt returns the domain timestamp.
func (e UnverifiedContactEditedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// ContactDoNotContactSetV1 signals staff turned a number's do-not-contact mark on or off, through ContactID (the contact they were
// looking at). Platform-scoped. The mark belongs to the number, so the event names it (MobileE164, like the created event) and
// carries the register's Version after the change: the subscriber that takes the number's leads off the marketplace applies the
// event to a lead only when the version is newer than the last one the lead applied.
type ContactDoNotContactSetV1 struct {
	platformMarker

	ContactID      string    `json:"contact_id"`
	MobileE164     string    `json:"mobile_e164"`
	Version        int64     `json:"version"`
	On             bool      `json:"on"`
	Reason         string    `json:"reason"`
	ByMembershipID string    `json:"by_membership_id"`
	OccurredAtUTC  time.Time `json:"occurred_at_utc"`
}

// Topic returns the wire alias.
func (ContactDoNotContactSetV1) Topic() string { return "platform.contact_do_not_contact_set.v1" }

// OccurredAt returns the domain timestamp.
func (e ContactDoNotContactSetV1) OccurredAt() time.Time { return e.OccurredAtUTC }

var (
	_ Platform = UnverifiedContactEditedV1{}
	_          = register(UnverifiedContactEditedV1{})
	_ Platform = ContactDoNotContactSetV1{}
	_          = register(ContactDoNotContactSetV1{})
)
