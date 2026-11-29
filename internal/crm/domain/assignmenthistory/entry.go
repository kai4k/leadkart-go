// Package assignmenthistory defines the AssignmentHistory aggregate per
// ADR 0060.
//
// AssignmentHistory is the append-only assignment audit for a CrmLead.
// Each row captures one assignment event (who was assigned, by whom,
// when, optional reason).
//
// Per ADR 0060: the latest row by [Entry.AssignedAt] for a given lead IS
// the current assignee — but for hot-path reads the value is mirrored
// onto [crmlead.CrmLead.AssigneeMembershipID]. The history table is the
// audit/forensic-trail source of truth.
//
// Slice 1 emits the audit row + integration event from the same command
// handler as [crmlead.Assign]; query endpoints for the full history are
// deferred to Slice 2.
package assignmenthistory

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrInvalid is the sentinel returned (wrapped via %w) by [New] on
// invariant violation.
var ErrInvalid = errs.New(errs.KindInvalidInput, "assignment_history", "invalid assignment history entry")

// ID is the entry primary key — UUIDv7 string for B-tree locality.
type ID string

// IsZero reports whether ID is unset.
func (i ID) IsZero() bool { return i == "" }

// String returns the underlying UUID string.
func (i ID) String() string { return string(i) }

const reasonMaxLen = 1000

// Entry is the aggregate root. Append-only.
//
// Invariants enforced by [New]:
//   - ID + TenantID + LeadID non-zero.
//   - AssigneeMembershipID + AssignedByMembershipID non-empty.
//   - Reason ≤ reasonMaxLen.
//   - AssignedAt non-zero.
//
// PreviousAssignee is empty on the FIRST assignment for a lead.
type Entry struct {
	id                     ID
	tenantID               tenant.ID
	leadID                 crmlead.ID
	previousAssignee       string // empty for first assignment
	assigneeMembershipID   string
	assignedByMembershipID string // empty when platform staff made the move
	actOperatorID          string // the platform person behind a move made by staff; empty for a member
	reason                 string
	assignedAt             time.Time
	createdAt              time.Time
	batchID                string // empty for a single assignment; shared by the rows of one bulk call
}

// InBatch returns a copy of the entry that belongs to one bulk reassignment call (ADR 0076 L6).
func (e *Entry) InBatch(batchID string) (*Entry, error) {
	if err := validateUUIDString("batch id", strings.TrimSpace(batchID)); err != nil {
		return nil, err
	}
	c := *e
	c.batchID = batchID
	return &c, nil
}

// BatchID returns the bulk call this row was written by, empty for a single assignment.
func (e *Entry) BatchID() string { return e.batchID }

// New constructs a brand-new audit Entry. Append-only — no
// state-mutation methods after construction.
//
// Domain-event emission is NOT done here — assignment audit is
// orchestrated by the same command handler that mutates the CrmLead;
// the lead aggregate emits [crmlead.AssignedEvent] and the history
// row is a side-effect write. Keeping the entry mute keeps the
// integration-event vocabulary single-sourced (lead-assigned, not
// assignment-recorded).
//
// `now` is the injected clock (Pure Domain canon — ADR 0047). Caller
// (handler) passes the same wall-clock used for the lead-aggregate
// mutator so the audit row's CreatedAt aligns with AssignedAt.
func New(id ID, tenantID tenant.ID, leadID crmlead.ID, previousAssignee, assignee, assignedBy, reason string, assignedAt time.Time, now time.Time) (*Entry, error) {
	return NewAs(id, tenantID, leadID, previousAssignee, assignee, assignedBy, "", reason, assignedAt, now)
}

// NewAs is [New] for a move made by a member of the company (assignedBy) or by platform staff acting
// for it (actOperatorID, the operator's person, assignedBy empty): exactly one (ADR 0077).
func NewAs(id ID, tenantID tenant.ID, leadID crmlead.ID, previousAssignee, assignee, assignedBy, actOperatorID, reason string, assignedAt time.Time, now time.Time) (*Entry, error) {
	if id.IsZero() {
		return nil, fmt.Errorf("%w: id required", ErrInvalid)
	}
	if err := validateUUIDString("id", string(id)); err != nil {
		return nil, err
	}
	if err := validateUUIDString("tenant id", strings.TrimSpace(tenantID.String())); err != nil {
		return nil, err
	}
	if leadID.IsZero() {
		return nil, fmt.Errorf("%w: lead id required", ErrInvalid)
	}
	if err := validateUUIDString("lead id", leadID.String()); err != nil {
		return nil, err
	}
	if err := validateUUIDString("assignee membership id", strings.TrimSpace(assignee)); err != nil {
		return nil, err
	}
	assignedBy, actOperatorID = strings.TrimSpace(assignedBy), strings.TrimSpace(actOperatorID)
	if (assignedBy == "") == (actOperatorID == "") {
		return nil, fmt.Errorf("%w: assigned-by: exactly one of a membership id or an operator person id", ErrInvalid)
	}
	if err := validateOptionalUUID("assigned-by membership id", assignedBy); err != nil {
		return nil, err
	}
	if err := validateOptionalUUID("assigned-by operator person id", actOperatorID); err != nil {
		return nil, err
	}
	if err := validateOptionalUUID("previous assignee membership id", strings.TrimSpace(previousAssignee)); err != nil {
		return nil, err
	}
	if err := textlimit.Bytes("reason", reason, reasonMaxLen); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if assignedAt.IsZero() {
		return nil, fmt.Errorf("%w: assigned_at required", ErrInvalid)
	}
	if now.IsZero() {
		return nil, fmt.Errorf("%w: now required", ErrInvalid)
	}
	return &Entry{
		id:                     id,
		tenantID:               tenantID,
		leadID:                 leadID,
		previousAssignee:       previousAssignee,
		assigneeMembershipID:   assignee,
		assignedByMembershipID: assignedBy,
		actOperatorID:          actOperatorID,
		reason:                 reason,
		assignedAt:             assignedAt,
		createdAt:              now,
	}, nil
}

// validateUUIDString enforces the H6 reviewer rule (see [crmlead] +
// [calllog]): every domain ID stored on an Entry must parse as a UUID
// at AGGREGATE-CONSTRUCTION time, not later at the outbox boundary —
// otherwise a malformed ID that sneaks past command validation panics
// from the request path when the adapter parses it.
func validateUUIDString(name, val string) error {
	if val == "" {
		return fmt.Errorf("%w: %s required", ErrInvalid, name)
	}
	if _, err := uuid.Parse(val); err != nil {
		return fmt.Errorf("%w: %s not a valid uuid", ErrInvalid, name)
	}
	return nil
}

// validateOptionalUUID is the empty-allowed variant — previousAssignee
// is empty on the first assignment for a lead.
func validateOptionalUUID(name, val string) error {
	if val == "" {
		return nil
	}
	return validateUUIDString(name, val)
}

// Snapshot is the persistence-layer DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID                     ID
	TenantID               tenant.ID
	LeadID                 crmlead.ID
	PreviousAssignee       string
	AssigneeMembershipID   string
	AssignedByMembershipID string
	ActOperatorID          string
	Reason                 string
	AssignedAt             time.Time
	CreatedAt              time.Time
	BatchID                string
}

// UnmarshalFromDB re-hydrates an Entry from persistence.
func UnmarshalFromDB(s Snapshot) *Entry {
	return &Entry{
		id:                     s.ID,
		tenantID:               s.TenantID,
		leadID:                 s.LeadID,
		previousAssignee:       s.PreviousAssignee,
		assigneeMembershipID:   s.AssigneeMembershipID,
		assignedByMembershipID: s.AssignedByMembershipID,
		actOperatorID:          s.ActOperatorID,
		reason:                 s.Reason,
		assignedAt:             s.AssignedAt,
		createdAt:              s.CreatedAt,
		batchID:                s.BatchID,
	}
}

// ----- Getters --------------------------------------------------------------

// ID returns the entry primary key.
func (e *Entry) ID() ID { return e.id }

// TenantID returns the owning tenant.
func (e *Entry) TenantID() tenant.ID { return e.tenantID }

// LeadID returns the parent lead.
func (e *Entry) LeadID() crmlead.ID { return e.leadID }

// PreviousAssignee returns the assignee being replaced, empty on the
// first assignment for the lead.
func (e *Entry) PreviousAssignee() string { return e.previousAssignee }

// AssigneeMembershipID returns the newly-assigned member.
func (e *Entry) AssigneeMembershipID() string { return e.assigneeMembershipID }

// AssignedByMembershipID returns the member who performed the assignment; empty when platform
// staff did ([Entry.ByStaff]).
func (e *Entry) AssignedByMembershipID() string { return e.assignedByMembershipID }

// ActOperatorID returns the platform person behind an assignment made by staff, empty for a member.
// It is the platform's own trail: the company-facing reads never show it.
func (e *Entry) ActOperatorID() string { return e.actOperatorID }

// ByStaff reports whether platform staff made the assignment.
func (e *Entry) ByStaff() bool { return e.assignedByMembershipID == "" && e.actOperatorID != "" }

// Reason returns the optional audit reason supplied at assignment.
func (e *Entry) Reason() string { return e.reason }

// AssignedAt returns the wall-clock time of the assignment.
func (e *Entry) AssignedAt() time.Time { return e.assignedAt }

// CreatedAt returns the row-insert timestamp.
func (e *Entry) CreatedAt() time.Time { return e.createdAt }
