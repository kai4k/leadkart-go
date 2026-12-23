package membership

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// Event is the SEALED marker interface for Membership domain events.
// Sealed via the unexported isMembershipEvent() method so only types
// in this package can satisfy it — same shape as role.Event.
//
// Domain events deliberately do NOT carry wire concerns (Topic / V1
// alias / occurred-at-as-method). Wire-versioning lives in
// integrationevents.*V1 per Vernon IDDD ch. 8 ("Domain Events vs.
// Integration Events"): a v2 wire rename must NOT force a domain edit.
// The integration mapper in internal/identity/integrationevents/
// type-switches on these structs and emits the canonical V1 envelope.
type Event interface {
	isMembershipEvent()
}

// Source is how a membership came to be: the closed list of the [Registered] events.
type Source string

// The sources of a membership.
const (
	// SourceManual: a person added the member (POST /users, a company's first admin).
	SourceManual Source = "manual"
	// SourceImport: a team import created it.
	SourceImport Source = "import"
)

// Registered fires on [New] and [NewImported]: the membership came to be. The repository's drain
// turns every one of a transaction into one batched integration event, so a manual add and an
// import chunk publish the same fact (design 2026-12-12 §4.8). ReportsTo and ReportsToActive are
// facts AT registration: the manager the member joined under and whether that manager was Active
// then (an Inactive manager cannot open the notice yet), never read again later.
type Registered struct {
	MembershipID ID
	PersonID     person.ID
	TenantID     tenancy.ID
	// ReportsTo is the manager the member joined under; zero = top of the tree.
	ReportsTo ID
	// ReportsToActive is whether ReportsTo was an Active member when the member joined.
	ReportsToActive bool
	Source          Source
	// CreatedBy is the member who made this one; zero on a system path (a first admin, or platform staff
	// importing inside the operator scope, who have no membership in the company).
	CreatedBy ID
	// ImportID is the import that created the member, canonical; empty for a manual add.
	ImportID string
	At       time.Time
}

func (Registered) isMembershipEvent() {}

// SwitchedOffEvent fires when a Membership transitions Active → Inactive (ADR 0079): still
// with the company, no hand-over, cannot sign in.
type SwitchedOffEvent struct {
	MembershipID ID
	PersonID     person.ID
	TenantID     tenancy.ID
	Reason       string
	At           time.Time
}

func (SwitchedOffEvent) isMembershipEvent() {}

// ActivatedEvent fires when a Membership transitions Inactive → Active (ADR 0079). Reason is
// optional (empty when none was given).
type ActivatedEvent struct {
	MembershipID ID
	PersonID     person.ID
	TenantID     tenancy.ID
	Reason       string
	At           time.Time
}

func (ActivatedEvent) isMembershipEvent() {}

// LeftEvent fires when a Membership transitions Active or Inactive → Left (ADR 0079).
type LeftEvent struct {
	MembershipID ID
	PersonID     person.ID
	TenantID     tenancy.ID
	Reason       string
	At           time.Time
	// Handover is the plan for the leaver's work (ADR 0077); the zero value means none.
	Handover HandoverPlan
}

func (LeftEvent) isMembershipEvent() {}

// ReactivatedEvent fires when a Membership transitions Left → Active.
type ReactivatedEvent struct {
	MembershipID ID
	PersonID     person.ID
	TenantID     tenancy.ID
	At           time.Time
}

func (ReactivatedEvent) isMembershipEvent() {}

// RoleAssignedEvent fires when a Role is assigned to the Membership.
// Subscribers: SecurityStamp invalidator (rotation triggers per
// `security.md`), audit log, integration-event mapper.
type RoleAssignedEvent struct {
	MembershipID ID
	PersonID     person.ID
	TenantID     tenancy.ID
	RoleID       role.ID
	At           time.Time
}

func (RoleAssignedEvent) isMembershipEvent() {}

// RoleRevokedEvent fires when a Role is removed from the Membership.
type RoleRevokedEvent struct {
	MembershipID ID
	PersonID     person.ID
	TenantID     tenancy.ID
	RoleID       role.ID
	At           time.Time
}

func (RoleRevokedEvent) isMembershipEvent() {}

// PermissionsUpdatedEvent fires when the per-Membership Granted /
// Revoked overlay changes. Single event per mutation regardless of
// granularity — subscribers care about "permissions changed for this
// Membership", not per-permission deltas. Triggers SecurityStamp
// rotation (per `security.md` "SecurityStamp rotation triggers").
type PermissionsUpdatedEvent struct {
	MembershipID ID
	PersonID     person.ID
	TenantID     tenancy.ID
	At           time.Time
}

func (PermissionsUpdatedEvent) isMembershipEvent() {}

// ProfileUpdatedEvent fires when Designation / Department /
// StatusMessage change. Bundle-update so wire payload reads
// coherently.
type ProfileUpdatedEvent struct {
	MembershipID  ID
	PersonID      person.ID
	TenantID      tenancy.ID
	Designation   string
	Department    string
	StatusMessage string
	// MobileChanged: this update set, cleared or endorsed the member's mobile; MobileSetByAdmin: the number
	// it holds now is admin-set ([Membership.MobileSetByAdmin]). Never the number itself (lane OW round 1,
	// review I-1): a consumer re-reads it.
	MobileChanged    bool
	MobileSetByAdmin bool
	At               time.Time
}

func (ProfileUpdatedEvent) isMembershipEvent() {}

// ManagerAssignedEvent fires when ReportsTo is set to a non-zero
// manager Membership ID. PreviousManager carried for audit-log
// narrative + hierarchy-cache invalidation.
type ManagerAssignedEvent struct {
	MembershipID    ID
	PersonID        person.ID
	TenantID        tenancy.ID
	ManagerID       ID
	PreviousManager ID
	At              time.Time
}

func (ManagerAssignedEvent) isMembershipEvent() {}

// ManagerRemovedEvent fires when ReportsTo is cleared (top-of-tree).
type ManagerRemovedEvent struct {
	MembershipID    ID
	PersonID        person.ID
	TenantID        tenancy.ID
	PreviousManager ID
	At              time.Time
}

func (ManagerRemovedEvent) isMembershipEvent() {}

// MovedToPersonEvent fires when [Membership.MoveToPerson] moves the membership to the person who
// holds its new email (ADR 0079 amendment, goal 5): the company changed the address its member
// signs in with, and only this company's membership follows it. The stamp-cache subscriber evicts
// both persons; the family subscriber ends the moved membership's sessions; Notifications tells
// the membership's inbox.
type MovedToPersonEvent struct {
	MembershipID ID
	TenantID     tenancy.ID
	FromPersonID person.ID
	ToPersonID   person.ID
	OldEmail     string
	NewEmail     string
	By           person.ID
	RequestID    string
	At           time.Time
}

func (MovedToPersonEvent) isMembershipEvent() {}
