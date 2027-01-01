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

// ContactVerifiedV1 signals staff verified a contact and set what its lead is published with (design 2.4, call 27): the lead is
// a second aggregate, written by the subscriber that consumes this event, so verify itself writes the contact only. The tier's
// default sale limit and base price are read at verify, so the snapshot is the verifier's moment. It carries no personal data:
// the subscriber reads the contact's form. Platform-scoped.
type ContactVerifiedV1 struct {
	platformMarker

	ContactID          string `json:"contact_id"`
	PlatformLeadID     string `json:"platform_lead_id"`
	Tier               string `json:"tier"`
	SaleLimit          int    `json:"sale_limit"`
	BasePricePaisa     int64  `json:"base_price_paisa"`
	PriceOverridePaisa *int64 `json:"price_override_paisa,omitzero"`
	GstVerified        bool   `json:"gst_verified"`
	// VerifiedVia is "call" for a person's verify and "batch" for an approved upload.
	VerifiedVia string `json:"verified_via"`
	// ConsentAskedBy and ConsentAt are set when the contact agreed to share its details (the one consent question).
	ConsentAskedBy string    `json:"consent_asked_by,omitzero"`
	ConsentAt      time.Time `json:"consent_at,omitzero"`
	PublicNote     string    `json:"public_note,omitzero"`
	// DoNotContactVersion is the register's version the contact was verified at: the lead follows only the changes after it.
	DoNotContactVersion    int64     `json:"do_not_contact_version,omitzero"`
	VerifiedByMembershipID string    `json:"verified_by_membership_id"`
	OccurredAtUTC          time.Time `json:"occurred_at_utc"`
}

// Topic returns the wire alias.
func (ContactVerifiedV1) Topic() string { return "platform.contact_verified.v1" }

// OccurredAt returns the domain timestamp.
func (e ContactVerifiedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

var (
	_ Platform = ContactVerifiedV1{}
	_          = register(ContactVerifiedV1{})
)

// ContactUploadApprovedV1 signals staff approved a bulk upload (marketplace D15): its open contacts are verified, one by one, with the
// tier, sale limit, base price and price override the approval fixed. It carries no personal data. Platform-scoped.
type ContactUploadApprovedV1 struct {
	platformMarker

	UploadID           string `json:"upload_id"`
	Tier               string `json:"tier"`
	SaleLimit          *int   `json:"sale_limit,omitzero"`
	PriceOverridePaisa *int64 `json:"price_override_paisa,omitzero"`
	BasePricePaisa     int64  `json:"base_price_paisa,omitzero"`
	Reason             string `json:"reason"`
	ByMembershipID     string `json:"by_membership_id"`

	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the wire alias.
func (ContactUploadApprovedV1) Topic() string { return "platform.contact_upload_approved.v1" }

// OccurredAt returns the domain timestamp.
func (e ContactUploadApprovedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

var (
	_ Platform = ContactUploadApprovedV1{}
	_          = register(ContactUploadApprovedV1{})
)

// ContactReverifiedV1 signals staff verified a published lead's contact again, with the consent they asked (design calls 24, 27): the
// call is logged on the contact (its one aggregate) and the lead follows by this event, moving its verification time and consent.
// It carries no personal data. Platform-scoped.
type ContactReverifiedV1 struct {
	platformMarker

	ContactID      string    `json:"contact_id"`
	PlatformLeadID string    `json:"platform_lead_id"`
	CallID         string    `json:"call_id"`
	ConsentAskedBy string    `json:"consent_asked_by"`
	ConsentAt      time.Time `json:"consent_at"`
	OccurredAtUTC  time.Time `json:"occurred_at_utc"`
}

// Topic returns the wire alias.
func (ContactReverifiedV1) Topic() string { return "platform.contact_reverified.v1" }

// OccurredAt returns the domain timestamp.
func (e ContactReverifiedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

var (
	_ Platform = ContactReverifiedV1{}
	_          = register(ContactReverifiedV1{})
)
