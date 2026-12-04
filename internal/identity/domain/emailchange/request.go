// Package emailchange defines the [Request] aggregate (ADR 0078): a member asks for their
// sign-in email to change, with a reason, and an approver decides.
//
// Lifecycle:
//
//	Pending → Approved  (the email changes in the same transaction)
//	        → Denied    (an approver refused, with a reason)
//	        → Cancelled (the requester withdrew it, a newer request superseded it,
//	                     the requester left the company, or the email was changed
//	                     directly by an admin)
//
// Who decides is set when the request is made ([Approver]): the company (an admin who
// outranks the requester) or LeadKart staff (the requester is a company owner or a
// super-admin member, or their person is active in more than one company). A pending
// company request moves to staff when its requester comes to hold such a rank
// ([Request.RouteToStaff]); it never moves back. The email itself
// lives on the person (person.Person.ChangeEmail); this aggregate is the request and its
// audit trail.
//
// Invariants:
//   - id, tenant, requester membership and person are set; the new address is valid and
//     differs from the current one; the reason is 1..[MaxReasonLength] characters of text.
//   - At most one Pending request per person, across every company: the partial unique
//     index uq_email_change_requests_pending, surfaced as [ErrPendingExists].
//   - Nobody decides their own request: a company decider is not the requester membership,
//     a staff decider is not the requester's person.
package emailchange

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MaxReasonLength bounds the requester's reason and the decider's reason (the DB CHECKs
// in migration 20261203020002 match).
const MaxReasonLength = 500

// ErrInvalid is a construction or decision input that breaks an invariant. 422.
var ErrInvalid = errs.New(errs.KindInvalidInput, "email_change_request", "invalid email change request")

// ErrSameEmail means the requested address is the person's current one. 422.
var ErrSameEmail = errs.New(errs.KindInvalidInput, "email_change_request", "the new email is the current email")

// ErrNotPending refuses a decision on a request that is no longer pending. 409.
var ErrNotPending = errs.New(errs.KindConflict, "email_change_request", "email change request is not pending")

// ErrSelfDecision refuses the requester deciding their own request. 403.
var ErrSelfDecision = errs.New(errs.KindPermissionDenied, "email_change_request", "nobody decides their own email change request")

// ErrPendingExists means the person already has a pending request (in another company; one in
// the same company is superseded). 409.
var ErrPendingExists = errs.New(errs.KindAlreadyExists, "email_change_request", "a pending email change request already exists")

// ErrNotFound means no such request in the caller's scope (enumeration-safe, ADR 0044). 404.
var ErrNotFound = errs.New(errs.KindNotFound, "email_change_request", "email change request not found")

// ID is the request primary key (UUIDv7 string form).
type ID string

// IsZero reports whether the ID is unset.
func (i ID) IsZero() bool { return i == "" }

// String returns the underlying UUID string.
func (i ID) String() string { return string(i) }

// State is the workflow state. Mirrors the DB CHECK.
type State string

// The states.
const (
	StatePending   State = "pending"
	StateApproved  State = "approved"
	StateDenied    State = "denied"
	StateCancelled State = "cancelled"
)

// Approver is who decides the request, fixed when it is made.
type Approver string

// The approvers.
const (
	// ApproverCompany: an admin of the requester's company who outranks them.
	ApproverCompany Approver = "company"
	// ApproverPlatform: LeadKart staff, through the platform surface.
	ApproverPlatform Approver = "platform"
)

// Valid reports whether a is one of the approvers.
func (a Approver) Valid() bool { return a == ApproverCompany || a == ApproverPlatform }

// CancelCause is why a request ended Cancelled: a closed set (the wire's cancel_cause).
type CancelCause string

// The cancel causes.
const (
	// CancelWithdrawn: the requester withdrew it.
	CancelWithdrawn CancelCause = "withdrawn"
	// CancelSuperseded: the requester made a newer request.
	CancelSuperseded CancelCause = "superseded"
	// CancelRequesterLeft: the requester's membership was deactivated (ADR 0077).
	CancelRequesterLeft CancelCause = "requester_left"
	// CancelEmailChanged: an admin or staff changed the email directly.
	CancelEmailChanged CancelCause = "email_changed"
)

// Decider is who decided: a company member (Membership) or LeadKart staff (Person, the
// operator's person). Exactly one is set.
type Decider struct {
	Membership membership.ID
	Person     person.ID
}

func (d Decider) valid() bool { return d.Membership.IsZero() != d.Person.IsZero() }

// Request is the aggregate root. Tenant-scoped: the requester's company.
type Request struct {
	id           ID
	tenantID     tenant.ID
	requester    membership.ID
	personID     person.ID
	currentEmail email.Address
	newEmail     email.Address
	reason       string
	approver     Approver

	state          State
	decidedBy      Decider
	decidedAt      time.Time
	decisionReason string
	cancelCause    CancelCause

	createdAt time.Time
	updatedAt time.Time

	events []Event
}

// New makes a Pending request. current is the person's email now; newEmail must differ.
// requesterRank rides only the [RequestedEvent] (who is told about the request).
func New(id ID, tenantID tenant.ID, requester membership.ID, personID person.ID, current, newEmail email.Address,
	reason string, approver Approver, requesterRank int, now time.Time,
) (*Request, error) {
	switch {
	case id.IsZero(), tenantID.IsZero(), requester.IsZero(), personID.IsZero():
		return nil, fmt.Errorf("%w: id, tenant, requester and person required", ErrInvalid)
	case current.IsZero(), newEmail.IsZero():
		return nil, fmt.Errorf("%w: the current and the new email are required", ErrInvalid)
	case !approver.Valid():
		return nil, fmt.Errorf("%w: approver %q", ErrInvalid, approver)
	case newEmail.Equal(current):
		return nil, ErrSameEmail
	}
	trimmed, err := checkReason("reason", reason, true)
	if err != nil {
		return nil, err
	}
	now = now.UTC()
	r := &Request{
		id: id, tenantID: tenantID, requester: requester, personID: personID,
		currentEmail: current, newEmail: newEmail, reason: trimmed, approver: approver,
		state: StatePending, createdAt: now, updatedAt: now,
	}
	r.events = append(r.events, RequestedEvent{
		RequestID: id, TenantID: tenantID, RequesterMembershipID: requester, PersonID: personID,
		Approver: approver, RequesterRank: requesterRank, At: now,
	})
	return r, nil
}

// checkReason trims s and checks its length and text; required refuses an empty one.
func checkReason(field, s string, required bool) (string, error) {
	trimmed := strings.TrimSpace(s)
	n := utf8.RuneCountInString(trimmed)
	if required && n == 0 {
		return "", fmt.Errorf("%w: %s required", ErrInvalid, field)
	}
	if n > MaxReasonLength {
		return "", fmt.Errorf("%w: %s longer than %d characters", ErrInvalid, field, MaxReasonLength)
	}
	if err := humantext.Check(field, trimmed); err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return trimmed, nil
}

// decide is the guard every decision passes: pending, a decider, never the requester.
func (r *Request) decide(by Decider) error {
	if r.state != StatePending {
		return fmt.Errorf("%w: %s", ErrNotPending, r.state)
	}
	if !by.valid() {
		return fmt.Errorf("%w: exactly one decider required", ErrInvalid)
	}
	if by.Membership == r.requester || by.Person == r.personID {
		return ErrSelfDecision
	}
	return nil
}

// Approve moves Pending → Approved. The caller changes the person's email to
// [Request.NewEmail] in the same transaction.
func (r *Request) Approve(by Decider, now time.Time) error {
	if err := r.decide(by); err != nil {
		return err
	}
	r.close(StateApproved, by, "", "", now)
	r.events = append(r.events, ApprovedEvent{RequestID: r.id, TenantID: r.tenantID, PersonID: r.personID, DecidedBy: by, At: r.updatedAt})
	return nil
}

// Deny moves Pending → Denied; reason is required.
func (r *Request) Deny(by Decider, reason string, now time.Time) error {
	if err := r.decide(by); err != nil {
		return err
	}
	trimmed, err := checkReason("decision_reason", reason, true)
	if err != nil {
		return err
	}
	r.close(StateDenied, by, trimmed, "", now)
	r.events = append(r.events, DeniedEvent{
		RequestID: r.id, TenantID: r.tenantID, RequesterMembershipID: r.requester, PersonID: r.personID,
		DecidedBy: by, Reason: trimmed, At: r.updatedAt,
	})
	return nil
}

// Cancel moves Pending → Cancelled for cause. by is who caused it: the requester for
// [CancelWithdrawn] and [CancelSuperseded], the admin for [CancelRequesterLeft] and
// [CancelEmailChanged] (zero when staff did).
func (r *Request) Cancel(cause CancelCause, by membership.ID, now time.Time) error {
	if r.state != StatePending {
		return fmt.Errorf("%w: %s", ErrNotPending, r.state)
	}
	switch cause {
	case CancelWithdrawn, CancelSuperseded, CancelRequesterLeft, CancelEmailChanged:
	default:
		return fmt.Errorf("%w: cancel cause %q", ErrInvalid, cause)
	}
	r.close(StateCancelled, Decider{}, "", cause, now)
	r.events = append(r.events, CancelledEvent{RequestID: r.id, TenantID: r.tenantID, PersonID: r.personID, Cause: cause, By: by, At: r.updatedAt})
	return nil
}

// RouteToStaff makes a pending company request LeadKart staff's: its requester came to hold a
// rank only staff decide (a company owner or a super-admin member) after asking (re-review 2
// RR2-M5). It reports whether the request moved; one that is already staff's, or decided, stays.
func (r *Request) RouteToStaff(now time.Time) bool {
	if r.state != StatePending || r.approver != ApproverCompany {
		return false
	}
	r.approver, r.updatedAt = ApproverPlatform, now.UTC()
	r.events = append(r.events, ReroutedEvent{
		RequestID: r.id, TenantID: r.tenantID, RequesterMembershipID: r.requester, PersonID: r.personID, At: r.updatedAt,
	})
	return true
}

func (r *Request) close(s State, by Decider, reason string, cause CancelCause, now time.Time) {
	r.state, r.decidedBy, r.decisionReason, r.cancelCause = s, by, reason, cause
	r.decidedAt, r.updatedAt = now.UTC(), now.UTC()
}

// ID returns the primary key.
func (r *Request) ID() ID { return r.id }

// TenantID returns the requester's company.
func (r *Request) TenantID() tenant.ID { return r.tenantID }

// RequesterMembershipID returns the membership that asked.
func (r *Request) RequesterMembershipID() membership.ID { return r.requester }

// PersonID returns the person whose email would change.
func (r *Request) PersonID() person.ID { return r.personID }

// CurrentEmail returns the email when the request was made.
func (r *Request) CurrentEmail() email.Address { return r.currentEmail }

// NewEmail returns the requested email.
func (r *Request) NewEmail() email.Address { return r.newEmail }

// Reason returns the requester's reason.
func (r *Request) Reason() string { return r.reason }

// Approver returns who decides.
func (r *Request) Approver() Approver { return r.approver }

// State returns the workflow state.
func (r *Request) State() State { return r.state }

// DecidedBy returns who approved or denied (zero otherwise).
func (r *Request) DecidedBy() Decider { return r.decidedBy }

// DecidedAt returns when the request left Pending (zero while pending).
func (r *Request) DecidedAt() time.Time { return r.decidedAt }

// DecisionReason returns the denial's reason (empty otherwise).
func (r *Request) DecisionReason() string { return r.decisionReason }

// CancelCause returns why the request was cancelled (empty otherwise).
func (r *Request) CancelCause() CancelCause { return r.cancelCause }

// CreatedAt returns when the request was made.
func (r *Request) CreatedAt() time.Time { return r.createdAt }

// UpdatedAt returns the last change.
func (r *Request) UpdatedAt() time.Time { return r.updatedAt }

// Snapshot is the persistence shape consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID             ID
	TenantID       tenant.ID
	Requester      membership.ID
	PersonID       person.ID
	CurrentEmail   email.Address
	NewEmail       email.Address
	Reason         string
	Approver       Approver
	State          State
	DecidedBy      Decider
	DecidedAt      time.Time
	DecisionReason string
	CancelCause    CancelCause
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// UnmarshalFromDB rehydrates a request; no validation, no events.
func UnmarshalFromDB(s Snapshot) *Request {
	return &Request{
		id: s.ID, tenantID: s.TenantID, requester: s.Requester, personID: s.PersonID,
		currentEmail: s.CurrentEmail, newEmail: s.NewEmail, reason: s.Reason, approver: s.Approver,
		state: s.State, decidedBy: s.DecidedBy, decidedAt: s.DecidedAt, decisionReason: s.DecisionReason,
		cancelCause: s.CancelCause, createdAt: s.CreatedAt, updatedAt: s.UpdatedAt,
	}
}

// PullEvents drains the recorded events.
func (r *Request) PullEvents() []Event {
	out := r.events
	r.events = nil
	return out
}
