// Package approval owns the [Request] aggregate: a member's request that someone above them allow
// what their own limit does not cover — a quotation discount, or the write-off of an unpaid balance.
//
// State machine:
//
//	pending → approved | rejected | withdrawn | superseded
//	approved → superseded   (a discount, when the quotation is revised)
//
// A discount request is tied to one quotation revision (Salesforce CPQ / HubSpot canon): revising the
// quotation supersedes it. A write-off request posts its write-off in the approver's transaction.
//
// Who decides (ADR 0076 W10, extended): not the requester; a member above the requester in the
// reporting tree, or of the Administrator tier; strictly senior to the requester (the requester's
// rank is stamped on the request); holding the kind's approving permission (the route checks it);
// and with a limit that covers the value. Any such member may decide: no serial steps.
package approval

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/impersonationrefusal"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// ErrInvalid is an invariant violation (ctor + mutator). Map to 422.
var ErrInvalid = errors.New("approval: invalid")

// ErrInvalidTransition is a decision on a request that is no longer pending. Map to 409.
var ErrInvalidTransition = errors.New("approval: invalid state transition")

// ErrNotFound is a request that does not exist, or one the caller may not see. Map to 404.
var ErrNotFound = errors.New("approval: not found")

// The other sentinels: the decide refusals map to 403, the request refusals to 409.
var (
	// ErrWithinLimit: the value is within the requester's own limit, so there is nothing to ask.
	ErrWithinLimit = errors.New("approval: within the requester's own limit")
	// ErrAlreadyPending: the subject already has a pending request (one at a time).
	ErrAlreadyPending = errors.New("approval: a request is already pending")
	// ErrAlreadyApproved: the quotation revision's discount is already approved.
	ErrAlreadyApproved = errors.New("approval: already approved")
	// ErrSelfDecision: the requester may not decide their own request.
	ErrSelfDecision = errors.New("approval: the requester may not decide their own request")
	// ErrNotSenior: the decider does not strictly outrank the requester.
	ErrNotSenior = errors.New("approval: the decider does not outrank the requester")
	// ErrNotAbove: the decider is neither above the requester in the reporting tree nor of the
	// Administrator tier.
	ErrNotAbove = errors.New("approval: the decider is not above the requester")
	// ErrOverDeciderLimit: the value is above the decider's own limit.
	ErrOverDeciderLimit = errors.New("approval: the value is above the decider's limit")
	// ErrNotPermitted: the decider does not hold the kind's approving permission.
	ErrNotPermitted = errors.New("approval: the decider does not hold the approving permission")
	// ErrNotRequester: only the requester may withdraw.
	ErrNotRequester = errors.New("approval: only the requester may withdraw")
)

// Reason bounds (runes), matching the column CHECK.
const (
	MinReasonChars = 10
	MaxReasonChars = 1000
)

// ID is a UUIDv7 minted at command time.
type ID string

// String returns the UUID.
func (id ID) String() string { return string(id) }

// Kind is what is being asked for.
type Kind string

// The kinds; wire-stable, matching the kind CHECK.
const (
	KindDiscount Kind = "discount"
	KindWriteOff Kind = "write_off"
)

// ParseKind reads an untrusted kind.
func ParseKind(raw string) (Kind, error) {
	switch k := Kind(raw); k {
	case KindDiscount, KindWriteOff:
		return k, nil
	}
	return "", fmt.Errorf("%w: kind %q", ErrInvalid, raw)
}

// State is the lifecycle position.
type State string

// The states; wire-stable, matching the state CHECK.
const (
	StatePending    State = "pending"
	StateApproved   State = "approved"
	StateRejected   State = "rejected"
	StateWithdrawn  State = "withdrawn"
	StateSuperseded State = "superseded"
)

// Subject is what a request is about: a quotation revision (discount) or an order's invoice
// (write-off). Ids are strings so this package imports no other aggregate.
type Subject struct {
	QuotationID    string
	RevisionNumber int64
	OrderID        string
	InvoiceID      string
	// Ref is the subject's human number (QT-0935, SO-1042) and CustomerLeadID its customer, both
	// fixed when the request is raised, so a page of requests reads no document.
	Ref            string
	CustomerLeadID string
}

// Request is the aggregate root (one row in orders.approval_requests).
type Request struct {
	id             ID
	tenantID       tenancy.ID
	kind           Kind
	subject        Subject
	requestedValue int64 // bps for a discount, paise for a write-off
	limitAtRequest int64
	requester      memberid.ID
	requesterRank  int
	reason         string
	state          State
	decidedBy      *memberid.ID
	decidedAt      *time.Time
	decisionReason string
	writeOffID     string
	createdAt      time.Time
	version        int64 // bumped by the database on every write

	events []Event
}

// NewInput is the constructor input.
type NewInput struct {
	ID       ID
	TenantID tenancy.ID
	Kind     Kind
	Subject  Subject
	// RequestedValue is the discount in bps or the write-off in paise.
	RequestedValue int64
	// LimitAtRequest is the requester's own limit when they asked; the value must be above it.
	LimitAtRequest int64
	Requester      memberid.ID
	RequesterRank  int
	Reason         string
	Now            time.Time
}

// New raises a pending request. A value within the requester's own limit is [ErrWithinLimit].
func New(in NewInput) (*Request, error) {
	if in.ID == "" || in.TenantID == "" || in.Requester == "" || in.Now.IsZero() {
		return nil, fmt.Errorf("%w: id, tenant, requester and now required", ErrInvalid)
	}
	// Within the requester's own limit there is nothing to ask, whatever else is wrong (a 0% revision
	// answers within_limit, not invalid).
	if in.RequestedValue <= in.LimitAtRequest {
		return nil, ErrWithinLimit
	}
	if err := checkSubject(in); err != nil {
		return nil, err
	}
	reason, err := checkReason(in.Reason, MinReasonChars)
	if err != nil {
		return nil, err
	}
	r := &Request{
		id: in.ID, tenantID: in.TenantID, kind: in.Kind, subject: in.Subject,
		requestedValue: in.RequestedValue, limitAtRequest: in.LimitAtRequest,
		requester: in.Requester, requesterRank: in.RequesterRank, reason: reason,
		state: StatePending, createdAt: in.Now,
	}
	r.events = append(r.events, RequestedEvent{Request: r.snapshotRef()})
	return r, nil
}

// checkSubject checks that the subject and the value fit the kind.
func checkSubject(in NewInput) error {
	switch in.Kind {
	case KindDiscount:
		if in.Subject.QuotationID == "" || in.Subject.RevisionNumber < 1 || in.Subject.OrderID != "" || in.Subject.InvoiceID != "" {
			return fmt.Errorf("%w: a discount request names one quotation revision", ErrInvalid)
		}
		if in.RequestedValue < 1 || in.RequestedValue >= 10000 {
			return fmt.Errorf("%w: requested discount must be 1..9999 bps", ErrInvalid)
		}
	case KindWriteOff:
		if in.Subject.OrderID == "" || in.Subject.InvoiceID == "" || in.Subject.QuotationID != "" || in.Subject.RevisionNumber != 0 {
			return fmt.Errorf("%w: a write-off request names one order's invoice", ErrInvalid)
		}
		if in.RequestedValue < 1 {
			return fmt.Errorf("%w: requested write-off must be positive", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: kind %q", ErrInvalid, in.Kind)
	}
	if in.Subject.Ref == "" || in.Subject.CustomerLeadID == "" {
		return fmt.Errorf("%w: subject ref and customer required", ErrInvalid)
	}
	return nil
}

func checkReason(raw string, minChars int) (string, error) {
	reason := strings.TrimSpace(raw)
	n := utf8.RuneCountInString(reason)
	if n < minChars || n > MaxReasonChars {
		return "", fmt.Errorf("%w: reason must be %d..%d characters", ErrInvalid, minChars, MaxReasonChars)
	}
	if err := textlimit.NoNUL("reason", reason); err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return reason, nil
}

// CheckNote trims an approver's optional note and checks it may be stored.
func CheckNote(raw string) (string, error) { return checkReason(raw, 0) }

// Decider is who is deciding, with the facts the rule needs. The app works out Above (the requester
// is in the decider's reporting subtree, or the decider is of the Administrator tier) and
// LimitCovers (the decider's own limit for this kind covers the value) from the hierarchy and the
// company's policy.
type Decider struct {
	MembershipID memberid.ID
	Rank         *int
	Above        bool
	// Permitted: the decider holds the kind's approving permission.
	Permitted     bool
	LimitCovers   bool
	Impersonating bool
}

// MayView reports whether d may see the request at all: the requester, or a member above them who
// holds the approving permission. Anyone else is answered as if the request did not exist (404).
func (r *Request) MayView(d Decider) bool {
	return d.MembershipID == r.requester || (d.Above && d.Permitted)
}

// MayDecide applies the rule; nil means the decider may decide this request.
func (r *Request) MayDecide(d Decider) error {
	switch {
	case d.Impersonating:
		return impersonationrefusal.Err
	case d.MembershipID == r.requester:
		return ErrSelfDecision
	case !d.Above:
		return ErrNotAbove
	case !d.Permitted:
		return ErrNotPermitted
	case d.Rank == nil || *d.Rank >= r.requesterRank:
		return ErrNotSenior
	case !d.LimitCovers:
		return ErrOverDeciderLimit
	}
	return nil
}

// CheckDecidable is the guard every decision runs first: the request is pending and d may decide
// it. The approver's transaction calls it before it posts anything.
func (r *Request) CheckDecidable(d Decider) error {
	if r.state != StatePending {
		return fmt.Errorf("%w: request is %s", ErrInvalidTransition, r.state)
	}
	return r.MayDecide(d)
}

func (r *Request) decide(d Decider, to State, reason, writeOffID string, now time.Time) error {
	if err := r.CheckDecidable(d); err != nil {
		return err
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	by := d.MembershipID
	r.state, r.decidedBy, r.decidedAt, r.decisionReason, r.writeOffID = to, &by, &now, reason, writeOffID
	r.events = append(r.events, DecidedEvent{Request: r.snapshotRef()})
	return nil
}

// Approve grants the request. For a write-off, writeOffID names the write-off the approver's
// transaction posts; it is empty for a discount.
func (r *Request) Approve(d Decider, writeOffID string, now time.Time) error {
	return r.ApproveNoted(d, writeOffID, "", now)
}

// ApproveNoted is [Request.Approve] keeping the approver's note ([CheckNote]) on the request.
func (r *Request) ApproveNoted(d Decider, writeOffID, note string, now time.Time) error {
	if (r.kind == KindWriteOff) != (writeOffID != "") {
		return fmt.Errorf("%w: a write-off approval posts exactly one write-off", ErrInvalid)
	}
	clean, err := CheckNote(note)
	if err != nil {
		return err
	}
	return r.decide(d, StateApproved, clean, writeOffID, now)
}

// Reject refuses the request; a reason is required (as for permission requests).
func (r *Request) Reject(d Decider, reason string, now time.Time) error {
	clean, err := checkReason(reason, 1)
	if err != nil {
		return err
	}
	return r.decide(d, StateRejected, clean, "", now)
}

// Withdraw is the requester taking a pending request back.
func (r *Request) Withdraw(by memberid.ID, now time.Time) error {
	if by != r.requester {
		return ErrNotRequester
	}
	if r.state != StatePending {
		return fmt.Errorf("%w: request is %s", ErrInvalidTransition, r.state)
	}
	r.state, r.decidedAt = StateWithdrawn, &now
	r.events = append(r.events, DecidedEvent{Request: r.snapshotRef()})
	return nil
}

// Supersede retires a discount request whose revision is no longer the quotation's tip. It reports
// whether the state changed (a decided or withdrawn request stays as it is, except an approval).
func (r *Request) Supersede(now time.Time) bool {
	if r.state != StatePending && r.state != StateApproved {
		return false
	}
	r.state = StateSuperseded
	if r.decidedAt == nil {
		r.decidedAt = &now
	}
	r.events = append(r.events, DecidedEvent{Request: r.snapshotRef()})
	return true
}

// ----- getters ------------------------------------------------------------------

// ID is the request's identity.
func (r *Request) ID() ID { return r.id }

// TenantID is the owning company.
func (r *Request) TenantID() tenancy.ID { return r.tenantID }

// Kind is what is asked for.
func (r *Request) Kind() Kind { return r.kind }

// Subject is the quotation revision or the order's invoice the request is about.
func (r *Request) Subject() Subject { return r.subject }

// RequestedValue is the discount (bps) or the write-off (paise) asked for.
func (r *Request) RequestedValue() int64 { return r.requestedValue }

// LimitAtRequest is the requester's own limit when they asked.
func (r *Request) LimitAtRequest() int64 { return r.limitAtRequest }

// Requester is who asked.
func (r *Request) Requester() memberid.ID { return r.requester }

// RequesterRank is the requester's rank when they asked.
func (r *Request) RequesterRank() int { return r.requesterRank }

// Reason is why they asked.
func (r *Request) Reason() string { return r.reason }

// State is the lifecycle position.
func (r *Request) State() State { return r.state }

// DecidedBy is the decider; nil while pending, for a withdrawal and for a supersede.
func (r *Request) DecidedBy() *memberid.ID { return r.decidedBy }

// DecidedAt is when the request left pending; nil while pending.
func (r *Request) DecidedAt() *time.Time { return r.decidedAt }

// DecisionReason is a rejection's reason.
func (r *Request) DecisionReason() string { return r.decisionReason }

// WriteOffID is the write-off an approved write-off request posted.
func (r *Request) WriteOffID() string { return r.writeOffID }

// CreatedAt is when the request was raised.
func (r *Request) CreatedAt() time.Time { return r.createdAt }

// Version is the stored row's write count when it was read.
func (r *Request) Version() int64 { return r.version }

// Snapshot is the persistence DTO for [UnmarshalFromDB].
type Snapshot struct {
	ID             ID
	TenantID       tenancy.ID
	Kind           Kind
	Subject        Subject
	RequestedValue int64
	LimitAtRequest int64
	Requester      memberid.ID
	RequesterRank  int
	Reason         string
	State          State
	DecidedBy      *memberid.ID
	DecidedAt      *time.Time
	DecisionReason string
	WriteOffID     string
	CreatedAt      time.Time
	Version        int64
}

// UnmarshalFromDB rehydrates without validating or emitting events.
func UnmarshalFromDB(s Snapshot) *Request {
	return &Request{
		id: s.ID, tenantID: s.TenantID, kind: s.Kind, subject: s.Subject,
		requestedValue: s.RequestedValue, limitAtRequest: s.LimitAtRequest,
		requester: s.Requester, requesterRank: s.RequesterRank, reason: s.Reason, state: s.State,
		decidedBy: s.DecidedBy, decidedAt: s.DecidedAt, decisionReason: s.DecisionReason,
		writeOffID: s.WriteOffID, createdAt: s.CreatedAt, version: s.Version,
	}
}

// PullEvents drains the recorded events.
func (r *Request) PullEvents() []Event {
	out := r.events
	r.events = nil
	return out
}
