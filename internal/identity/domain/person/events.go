package person

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
)

// Event is the SEALED marker interface for Person domain events.
// Sealed via the unexported isPersonEvent() method so only types in
// this package can satisfy it — same shape as role.Event.
//
// Domain events deliberately do NOT carry wire concerns (Topic / V1
// alias / occurred-at-as-method). Wire-versioning lives in
// integrationevents.*V1 per Vernon IDDD ch. 8 ("Domain Events vs.
// Integration Events"): a v2 wire rename must NOT force a domain edit.
// The integration mapper in internal/identity/integrationevents/
// type-switches on these structs and emits the canonical V1 envelope.
type Event interface {
	isPersonEvent()
}

// CreatedEvent fires when a new Person is created via [New].
type CreatedEvent struct {
	PersonID  ID
	Email     email.Address
	FirstName string
	LastName  string
	At        time.Time
}

func (CreatedEvent) isPersonEvent() {}

// ProfileUpdatedEvent fires when [Person.UpdateProfile] is called.
//
// Carries the OLD + NEW values so audit subscribers can render
// "Alice Sharma → Alice Sharma-Khan" diffs without re-hydrating the
// aggregate. Per .NET parent's MembershipProfileUpdatedEvent shape
// (with Person fields here, not Membership-tenant-scoped fields).
type ProfileUpdatedEvent struct {
	PersonID     ID
	OldFirstName string
	OldLastName  string
	NewFirstName string
	NewLastName  string
	At           time.Time
}

func (ProfileUpdatedEvent) isPersonEvent() {}

// EmailChangedEvent fires when [Person.ChangeEmail] re-addresses the person in every company
// (LeadKart staff, ADR 0078's platform edit). The stamp-cache and family-revocation
// subscribers react to it. By is who applied the change, RequestID the approved
// request (empty for a direct edit); NotifyTenantID and NotifyMembershipID name the
// inbox the Notifications module tells (empty: nobody is told).
type EmailChangedEvent struct {
	PersonID           ID
	OldEmail           email.Address
	NewEmail           email.Address
	By                 ID
	RequestID          string
	NotifyTenantID     string
	NotifyMembershipID string
	At                 time.Time
}

func (EmailChangedEvent) isPersonEvent() {}

// GloballySuspendedEvent fires when [Person.GloballySuspend] is called.
//
// Rare — compliance / fraud / cross-tenant abuse. Subscribers (auth,
// every module's session blacklist) MUST treat the Person as
// completely banned: kill all refresh-token families, block login,
// reject all authenticated calls.
type GloballySuspendedEvent struct {
	PersonID ID
	Reason   string
	At       time.Time
}

func (GloballySuspendedEvent) isPersonEvent() {}

// GlobalSuspensionLiftedEvent fires when [Person.LiftGlobalSuspension]
// reverses a previous global suspension. Subscribers re-enable login
// + remove the SIEM block.
type GlobalSuspensionLiftedEvent struct {
	PersonID ID
	At       time.Time
}

func (GlobalSuspensionLiftedEvent) isPersonEvent() {}

// SessionStartedEvent fires when [Person.StartSession] makes SessionID the person's
// session in Company (a sign-in, a choice or a switch; one device per login).
// PreviousSessionID is the session of the same company it replaced (zero when there was
// none): its access tokens are refused from now on and the session step revoked its refresh
// family in the same transaction (reason session_replaced, the audit row of the device that
// was signed out). Sessions in the person's other companies are untouched. Subscribers evict
// the cached session guard and, when a session was replaced, tell that company's admins the
// member signed in elsewhere (on another device).
type SessionStartedEvent struct {
	PersonID          ID
	SessionID         SessionID
	PreviousSessionID SessionID
	Company           SessionCompany
	At                time.Time
}

func (SessionStartedEvent) isPersonEvent() {}

// SessionEndedEvent fires when [Person.EndSession] signs the person out of SessionID,
// the current session of one of their companies (sign-out, revoking that device, signing
// out everywhere, a switch away): that company has no session of theirs until the next
// sign-in, and the session's access tokens are refused from now on. The revocation of its refresh family, in the same transaction,
// is its own audit row. Subscribers evict the cached session guard.
type SessionEndedEvent struct {
	PersonID  ID
	SessionID SessionID
	At        time.Time
}

func (SessionEndedEvent) isPersonEvent() {}
