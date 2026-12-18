// Package platformlead defines the PlatformLead aggregate: a verified lead sold to companies through the marketplace
// (BRD §6.2, ADR 0059, ADR 0065, design 2026-12-17 w2-marketplace).
//
// A lead is inventory resold up to its sale limit. It carries its listing facts (the sale limit and prices snapshotted
// when staff published it, the purchase count, the listing state) so browse sorts walk partial indexes, and the
// purchase states of its buyers: a purchase is a saga between this lead (it holds the slot) and the company's account
// (it takes the allowance): requested (slot held, purchase pending), then confirmed or failed (slot released).
//
// Per ADR 0059, RLS allows a company to see a lead while it is listed with a slot left, or while it holds a purchase
// of it; writes are platform-only. BRD §5 form fields live on the [leadform.Form] VO, snapshotted at verification.
package platformlead

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// ErrInvalid is the sentinel for invariant violations.
var ErrInvalid = errors.New("platformlead: invalid")

// Tier is the marketplace pricing/eligibility band of a lead (ADR 0065). The per-tier default sale limit and base price
// live in the platform.lead_tiers config table; staff snapshot them onto the lead when they publish it.
type Tier string

// Tier values — the closed set mirrored by the lead_tiers CHECK constraint.
const (
	TierStandard Tier = "standard"
	TierPriority Tier = "priority"
	TierPremium  Tier = "premium"
)

// IsValid reports whether t is one of the known tiers.
func (t Tier) IsValid() bool {
	switch t {
	case TierStandard, TierPriority, TierPremium:
		return true
	default:
		return false
	}
}

// String returns the underlying tier code.
func (t Tier) String() string { return string(t) }

// TierConfig is the per-tier marketplace config loaded from platform.lead_tiers: the default sale limit and base price
// a publish snapshots.
type TierConfig struct {
	Code             Tier
	DefaultSaleLimit int
	BasePricePaisa   int64
}

// ID is the lead primary key (UUIDv7 string).
type ID string

// IsZero reports whether i is unset.
func (i ID) IsZero() bool { return i == "" }

// String returns the underlying UUID string.
func (i ID) String() string { return string(i) }

// TenantID is the FK to identity.tenants.id — opaque from this module.
type TenantID string

// IsZero reports whether t is unset.
func (t TenantID) IsZero() bool { return t == "" }

// String returns the underlying UUID string.
func (t TenantID) String() string { return string(t) }

// PlatformLead is the aggregate root. The purchases slice is the consistency boundary of the sale limit and the
// one-purchase-per-company rule: it is hydrated under the lead's row lock, so a count check is race-free.
type PlatformLead struct {
	id                     ID
	sourceContactID        unverifiedcontact.ID
	form                   leadform.Form
	gstVerified            bool
	tier                   Tier
	listing                listing
	purchases              []*LeadPurchase // every purchase row of the lead, hydrated on the locked load
	verifiedAt             time.Time
	verifiedByMembershipID unverifiedcontact.MembershipID
	createdAt              time.Time

	newPurchases     []*LeadPurchase // requested this session; drained by the repository (INSERT)
	changedPurchases []*LeadPurchase // confirmed or failed this session; drained by the repository (UPDATE)
	events           []Event
}

// NewFromUnverifiedContact constructs a PlatformLead from a freshly verified contact's snapshot, the verifying agent's
// membership and what staff published it with (tier, sale limit and prices, snapshotted here). Called in the verify
// handler; the same transaction writes the contact.
func NewFromUnverifiedContact(
	id ID,
	sourceContactID unverifiedcontact.ID,
	form leadform.Form,
	verifiedBy unverifiedcontact.MembershipID,
	publish Publish,
	now time.Time,
) (*PlatformLead, error) {
	if err := validateUUID("id", id.String()); err != nil {
		return nil, err
	}
	if err := validateUUID("sourceContactID", sourceContactID.String()); err != nil {
		return nil, err
	}
	if err := validateUUID("verifiedBy", verifiedBy.String()); err != nil {
		return nil, err
	}
	if now.IsZero() {
		return nil, fmt.Errorf("%w: now required", ErrInvalid)
	}
	if strings.TrimSpace(form.ContactName()) == "" {
		return nil, fmt.Errorf("%w: form must be populated", ErrInvalid)
	}
	li, err := newListing(publish, now)
	if err != nil {
		return nil, err
	}
	l := &PlatformLead{
		id: id, sourceContactID: sourceContactID, form: form, gstVerified: publish.GstVerified, tier: publish.Tier,
		listing: li, verifiedAt: now, verifiedByMembershipID: verifiedBy, createdAt: now,
	}
	l.recordEvent(VerifiedEvent{PlatformLeadID: id, VerifiedAt: now, VerifiedByMembershipID: verifiedBy})
	return l, nil
}

// validateUUID enforces the H6 reviewer rule: every domain ID must parse as a UUID at AGGREGATE-CONSTRUCTION time, not
// later at the adapter boundary. Trims surrounding whitespace before parsing.
func validateUUID(name, val string) error {
	val = strings.TrimSpace(val)
	if val == "" {
		return fmt.Errorf("%w: %s required", ErrInvalid, name)
	}
	if _, err := uuid.Parse(val); err != nil {
		return fmt.Errorf("%w: %s not a valid uuid", ErrInvalid, name)
	}
	return nil
}

// Snapshot is the persistence-layer DTO consumed by [UnmarshalFromDB]. Purchases is hydrated only on the locked load
// of the purchase path; plain reads leave it nil.
type Snapshot struct {
	ID                     ID
	SourceContactID        unverifiedcontact.ID
	Form                   leadform.Form
	GstVerified            bool
	Tier                   Tier
	Listing                ListingSnapshot
	Purchases              []*LeadPurchase
	VerifiedAt             time.Time
	VerifiedByMembershipID unverifiedcontact.MembershipID
	CreatedAt              time.Time
}

// UnmarshalFromDB rehydrates the aggregate without re-validating.
func UnmarshalFromDB(s Snapshot) *PlatformLead {
	return &PlatformLead{
		id: s.ID, sourceContactID: s.SourceContactID, form: s.Form, gstVerified: s.GstVerified, tier: s.Tier,
		listing: listingFromSnapshot(s.Listing), purchases: s.Purchases, verifiedAt: s.VerifiedAt,
		verifiedByMembershipID: s.VerifiedByMembershipID, createdAt: s.CreatedAt,
	}
}

// ----- Getters --------------------------------------------------------------

// ID returns the lead primary key.
func (l *PlatformLead) ID() ID { return l.id }

// SourceContactID returns the originating UnverifiedContact FK.
func (l *PlatformLead) SourceContactID() unverifiedcontact.ID { return l.sourceContactID }

// Form returns the snapshotted BRD §5 lead-form VO.
func (l *PlatformLead) Form() leadform.Form { return l.form }

// GstVerified reports whether the external GST check has run.
func (l *PlatformLead) GstVerified() bool { return l.gstVerified }

// Tier returns the lead's marketplace tier.
func (l *PlatformLead) Tier() Tier { return l.tier }

// VerifiedAt returns the verification timestamp.
func (l *PlatformLead) VerifiedAt() time.Time { return l.verifiedAt }

// VerifiedByMembershipID returns the verifying Lead Agent.
func (l *PlatformLead) VerifiedByMembershipID() unverifiedcontact.MembershipID {
	return l.verifiedByMembershipID
}

// CreatedAt returns the row-creation timestamp.
func (l *PlatformLead) CreatedAt() time.Time { return l.createdAt }

// ----- Events --------------------------------------------------------------

// PullEvents drains and returns the recorded domain events.
func (l *PlatformLead) PullEvents() []Event {
	if len(l.events) == 0 {
		return nil
	}
	out := l.events
	l.events = nil
	return out
}

func (l *PlatformLead) recordEvent(e Event) {
	l.events = append(l.events, e)
}

// Event is the sealed marker interface.
type Event interface{ isPlatformLeadEvent() }

// VerifiedEvent fires on [NewFromUnverifiedContact] — every fresh lead.
type VerifiedEvent struct {
	PlatformLeadID         ID
	VerifiedAt             time.Time
	VerifiedByMembershipID unverifiedcontact.MembershipID
}

func (VerifiedEvent) isPlatformLeadEvent() {}
