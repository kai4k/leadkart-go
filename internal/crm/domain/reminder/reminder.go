// Package reminder defines the Reminder aggregate — the CRM module's
// notification surface per BRD §4.6.
//
// Reminder sources (BRD §4.5, §4.6, §4.7):
//
//   - [TypeCallback]   — auto-created by the CallLogged subscriber when
//     a caller records callback_window_start_at on the call log
//     ("contact was busy, call again at X").
//   - [TypeMatureLead] — auto-created daily by [MatureLeadScan] (BRD §4.7)
//     for converted leads with no order for the company's mature-lead days, and made due again each further
//     interval.
//   - [TypeManual]     — created via the HTTP surface by the assigned
//     sales executive or their manager.
//
// State machine (strict):
//
//	pending → sent      (terminal — user marked it fired)
//	pending → cancelled (terminal — user cancelled with a required reason)
//
// Tenant scoping (ADR 0062 — TDL canon): every state-mutating method
// rejects the aggregate when its tenant_id does not match the caller's
// scope at the SQL layer. Domain code carries TenantID as an explicit
// VO; ctx is never read.
package reminder

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// validateUUIDString returns ErrInvalid wrapping a clear message when
// `val` is not a RFC 9562 UUID. Empty input is REJECTED — callers with
// optional UUID fields should pass through [validateOptionalUUID].
func validateUUIDString(name, val string) error {
	if val == "" {
		return fmt.Errorf("%w: %s required", ErrInvalid, name)
	}
	if _, err := uuid.Parse(val); err != nil {
		return fmt.Errorf("%w: %s not a valid uuid", ErrInvalid, name)
	}
	return nil
}

// validateOptionalUUID is the empty-allowed variant. Returns nil if
// val is empty; otherwise validates per [validateUUIDString].
func validateOptionalUUID(name, val string) error {
	if val == "" {
		return nil
	}
	return validateUUIDString(name, val)
}

// ErrInvalid is the sentinel returned (wrapped via %w) by every factory
// + mutator on invariant violation. Callers branch via [errors.Is] in
// error-mapping middleware.
var ErrInvalid = errs.New(errs.KindInvalidInput, "reminder", "invalid reminder")

// ErrConflict is returned by [Reminder.MarkSent] / [Reminder.Cancel]
// when the reminder is already in a terminal state. Callers map to 409
// Conflict.
var ErrConflict = errs.New(errs.KindConflict, "reminder", "reminder is in a terminal state")

// ErrNotPending is returned by [Reminder.Reschedule] for a sent or cancelled reminder: history stays as it was
// (409 `reminder_not_pending`).
var ErrNotPending = errs.New(errs.KindConflict, "reminder", "reminder is not pending")

// ErrDueInPast is returned by [Reminder.Reschedule] when the new time is not after now (422 `due_in_past`).
var ErrDueInPast = errs.New(errs.KindInvalidInput, "reminder", "the new time must be in the future")

// ID is the reminder primary key — UUIDv7 string for B-tree locality.
type ID string

// IsZero reports whether ID is unset.
func (i ID) IsZero() bool { return i == "" }

// String returns the underlying UUID string.
func (i ID) String() string { return string(i) }

const (
	// notesMaxLen mirrors the CHECK constraint on crm.reminders.notes
	// in the slice-1 migration.
	notesMaxLen = 2000

	// cancelReasonMaxLen mirrors the CHECK constraint on
	// crm.reminders.cancel_reason.
	cancelReasonMaxLen = 1000
)

// Reminder is the aggregate root.
//
// Invariants (enforced by factories + state-transition methods):
//   - ID + TenantID + LeadID + AssignedToMembershipID non-zero.
//   - Type is a valid catalogue entry.
//   - State transitions follow the strict state machine: only Pending
//     reminders may be marked sent or cancelled.
//   - DueAt non-zero.
//   - For [TypeCallback], SourceCallLogID is REQUIRED + must be a UUID
//     (drives the at-most-one-pending-per-call partial unique index).
//   - For [TypeMatureLead] + [TypeManual], SourceCallLogID is empty.
type Reminder struct {
	id                     ID
	tenantID               tenancy.ID
	leadID                 crmlead.ID
	assignedToMembershipID string
	// responsibleMembershipID is the assignee's nearest active manager while the assignee has left
	// (ADR 0076 L4); empty when the assignee is active.
	responsibleMembershipID string
	createdByMembershipID   string // empty for subscriber / cron-created reminders
	sourceCallLogID         string // populated only for TypeCallback

	rtype Type
	state State

	dueAt time.Time
	notes string
	// dueNotifiedAt is when the due notice for the CURRENT due time was raised; zero while it has not been. A
	// reschedule clears it: the reminder notifies again at its new time.
	dueNotifiedAt time.Time

	// Terminal-state metadata.
	sentAt                   time.Time
	markedSentByMembershipID string
	cancelledAt              time.Time
	cancelledByMembershipID  string
	cancelReason             string

	createdAt time.Time

	// leadOwner is the owner of the reminder's lead, carried to the store for the follow-ups worklist's read model
	// (empty = the pool). A projection, not reminder state: no rule of this aggregate reads or decides on it, and a
	// reminder loaded from the store does not carry it back.
	leadOwner string

	events []Event
}

// NewCallbackReminder is the subscriber-side factory used by the
// CallLogged subscriber when the call carries a non-zero
// callback_window_start_at (BRD §4.5).
//
// `sourceCallLogID` must be a valid UUID — it's the natural-key the
// at-most-one-pending-per-call partial unique index uses. `createdBy`
// may be empty for the subscriber path; the underlying call-log's
// LoggedBy is the audit anchor.
func NewCallbackReminder(
	id ID,
	tenantID tenancy.ID,
	leadID crmlead.ID,
	assignedTo string,
	createdBy string,
	sourceCallLogID string,
	dueAt time.Time,
	notes string,
	now time.Time,
) (*Reminder, error) {
	if err := validateUUIDString("source call log id", strings.TrimSpace(sourceCallLogID)); err != nil {
		return nil, err
	}
	return newReminder(id, tenantID, leadID, assignedTo, createdBy, sourceCallLogID,
		TypeCallback, dueAt, notes, now)
}

// NewMatureLeadReminder is the daily-scan factory used by the
// MatureLeadScan river job (BRD §4.7) for converted leads with no
// order in the company's mature-lead days.
//
// `createdBy` is empty — these are system-created reminders. The
// assigned-to membership is the lead's current assignee.
func NewMatureLeadReminder(
	id ID,
	tenantID tenancy.ID,
	leadID crmlead.ID,
	assignedTo string,
	dueAt time.Time,
	notes string,
	now time.Time,
) (*Reminder, error) {
	return newReminder(id, tenantID, leadID, assignedTo, "", "",
		TypeMatureLead, dueAt, notes, now)
}

// NewManualReminder is the HTTP-path factory. The user supplies the
// assignee + due date + optional notes.
func NewManualReminder(
	id ID,
	tenantID tenancy.ID,
	leadID crmlead.ID,
	assignedTo string,
	createdBy string,
	dueAt time.Time,
	notes string,
	now time.Time,
) (*Reminder, error) {
	if err := validateUUIDString("created by membership id", strings.TrimSpace(createdBy)); err != nil {
		return nil, err
	}
	return newReminder(id, tenantID, leadID, assignedTo, createdBy, "",
		TypeManual, dueAt, notes, now)
}

// NewFirstCallReminder is the factory of the reminder the company's distribution rules raise when a lead is assigned (design call 23):
// call it by dueAt. System-created: no creator.
func NewFirstCallReminder(id ID, tenantID tenancy.ID, leadID crmlead.ID, assignedTo string, dueAt time.Time, notes string, now time.Time) (*Reminder, error) {
	return newReminder(id, tenantID, leadID, assignedTo, "", "", TypeFirstCall, dueAt, notes, now)
}

// newReminder is the shared invariant gate behind every public factory.
// Returns a [*Reminder] in [StatePending] that has emitted a single
// [CreatedEvent] (drained by the repository on Add).
func newReminder(
	id ID,
	tenantID tenancy.ID,
	leadID crmlead.ID,
	assignedTo string,
	createdBy string,
	sourceCallLogID string,
	rtype Type,
	dueAt time.Time,
	notes string,
	now time.Time,
) (*Reminder, error) {
	if id.IsZero() {
		return nil, fmt.Errorf("%w: id required", ErrInvalid)
	}
	if err := validateUUIDString("id", id.String()); err != nil {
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
	if err := validateUUIDString("assigned to membership id", strings.TrimSpace(assignedTo)); err != nil {
		return nil, err
	}
	if err := validateOptionalUUID("created by membership id", createdBy); err != nil {
		return nil, err
	}
	if !rtype.IsValid() {
		return nil, fmt.Errorf("%w: type %q invalid", ErrInvalid, rtype)
	}
	if dueAt.IsZero() {
		return nil, fmt.Errorf("%w: due_at required", ErrInvalid)
	}
	if err := textlimit.Chars("notes", notes, notesMaxLen); err != nil { // DB CHECK length() <= 2000 counts characters
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if now.IsZero() {
		return nil, fmt.Errorf("%w: now required", ErrInvalid)
	}
	r := &Reminder{
		id:                     id,
		tenantID:               tenantID,
		leadID:                 leadID,
		assignedToMembershipID: assignedTo,
		createdByMembershipID:  createdBy,
		sourceCallLogID:        sourceCallLogID,
		rtype:                  rtype,
		state:                  StatePending,
		dueAt:                  dueAt.UTC(),
		notes:                  notes,
		createdAt:              now.UTC(),
	}
	r.recordEvent(CreatedEvent{
		ReminderID:             id,
		TenantID:               tenantID,
		LeadID:                 leadID,
		AssignedToMembershipID: assignedTo,
		Type:                   rtype,
		DueAt:                  dueAt.UTC(),
		SourceCallLogID:        sourceCallLogID,
		CreatedByMembershipID:  createdBy,
		At:                     now.UTC(),
	})
	return r, nil
}

// Snapshot is the persistence-layer DTO consumed by [UnmarshalFromDB].
// Adapter code scans DB rows into this struct, then re-hydrates via
// [UnmarshalFromDB] — keeps the adapter free of internal field knowledge.
type Snapshot struct {
	ID                       ID
	TenantID                 tenancy.ID
	LeadID                   crmlead.ID
	AssignedToMembershipID   string
	ResponsibleMembershipID  string
	CreatedByMembershipID    string
	SourceCallLogID          string
	Type                     Type
	State                    State
	DueAt                    time.Time
	Notes                    string
	SentAt                   time.Time
	MarkedSentByMembershipID string
	CancelledAt              time.Time
	CancelledByMembershipID  string
	CancelReason             string
	DueNotifiedAt            time.Time
	CreatedAt                time.Time
}

// UnmarshalFromDB re-hydrates a Reminder from persistence. Used ONLY by
// the repository on read paths — does NOT re-validate invariants per
// TDL canon (Wild Workouts Nov 2025).
func UnmarshalFromDB(s Snapshot) *Reminder {
	return &Reminder{
		id:                       s.ID,
		tenantID:                 s.TenantID,
		leadID:                   s.LeadID,
		assignedToMembershipID:   s.AssignedToMembershipID,
		responsibleMembershipID:  s.ResponsibleMembershipID,
		createdByMembershipID:    s.CreatedByMembershipID,
		sourceCallLogID:          s.SourceCallLogID,
		rtype:                    s.Type,
		state:                    s.State,
		dueAt:                    s.DueAt,
		notes:                    s.Notes,
		sentAt:                   s.SentAt,
		markedSentByMembershipID: s.MarkedSentByMembershipID,
		cancelledAt:              s.CancelledAt,
		cancelledByMembershipID:  s.CancelledByMembershipID,
		cancelReason:             s.CancelReason,
		dueNotifiedAt:            s.DueNotifiedAt,
		createdAt:                s.CreatedAt,
	}
}

// ----- Getters --------------------------------------------------------------

// ProjectLeadOwner records, before the reminder is first stored, who owns its lead (empty: nobody), for the read
// model only.
func (r *Reminder) ProjectLeadOwner(owner string) { r.leadOwner = owner }

// LeadOwnerProjection is the owner [Reminder.ProjectLeadOwner] recorded, for the store to write; the aggregate
// itself never reads it.
func (r *Reminder) LeadOwnerProjection() string { return r.leadOwner }

// ID returns the reminder primary key.
func (r *Reminder) ID() ID { return r.id }

// TenantID returns the owning tenant.
func (r *Reminder) TenantID() tenancy.ID { return r.tenantID }

// LeadID returns the parent lead.
func (r *Reminder) LeadID() crmlead.ID { return r.leadID }

// AssignedToMembershipID returns the membership the reminder is for.
func (r *Reminder) AssignedToMembershipID() string { return r.assignedToMembershipID }

// ResponsibleMembershipID returns the member standing in for a departed assignee (ADR 0076 L4), or
// empty when the assignee is active.
func (r *Reminder) ResponsibleMembershipID() string { return r.responsibleMembershipID }

// CreatedByMembershipID returns the actor who created the reminder, or
// empty for subscriber / cron-created paths.
func (r *Reminder) CreatedByMembershipID() string { return r.createdByMembershipID }

// SourceCallLogID returns the parent call-log for [TypeCallback]
// reminders, or empty for other types.
func (r *Reminder) SourceCallLogID() string { return r.sourceCallLogID }

// Type returns the reminder type.
func (r *Reminder) Type() Type { return r.rtype }

// State returns the current lifecycle state.
func (r *Reminder) State() State { return r.state }

// DueAt returns the wall-clock the reminder is due at.
func (r *Reminder) DueAt() time.Time { return r.dueAt }

// Notes returns the optional free-text notes.
func (r *Reminder) Notes() string { return r.notes }

// DueNotifiedAt returns when the due notice for the current due time was raised; zero while it has not been.
func (r *Reminder) DueNotifiedAt() time.Time { return r.dueNotifiedAt }

// SentAt returns the terminal-Sent timestamp; zero when not in
// [StateSent].
func (r *Reminder) SentAt() time.Time { return r.sentAt }

// MarkedSentByMembershipID returns the actor who marked the reminder
// sent; empty when not in [StateSent].
func (r *Reminder) MarkedSentByMembershipID() string { return r.markedSentByMembershipID }

// CancelledAt returns the terminal-Cancelled timestamp; zero when not
// in [StateCancelled].
func (r *Reminder) CancelledAt() time.Time { return r.cancelledAt }

// CancelledByMembershipID returns the actor who cancelled the reminder;
// empty when not in [StateCancelled].
func (r *Reminder) CancelledByMembershipID() string { return r.cancelledByMembershipID }

// CancelReason returns the audit reason supplied at cancellation.
func (r *Reminder) CancelReason() string { return r.cancelReason }

// ClosedAt is the instant the reminder left the pending set: when it was sent or when it was
// cancelled; zero while it is pending. It is the sort key of a lead's closed reminders.
func (r *Reminder) ClosedAt() time.Time {
	if !r.sentAt.IsZero() {
		return r.sentAt
	}
	return r.cancelledAt
}

// CreatedAt returns the row-insert timestamp.
func (r *Reminder) CreatedAt() time.Time { return r.createdAt }

// ----- State transitions ----------------------------------------------------

// MarkSent transitions the reminder to [StateSent]. Idempotent on
// self-transition is REJECTED — once Sent, MarkSent again returns
// [ErrConflict] (the dashboard would otherwise re-fire). Refuses when
// the reminder is already in [StateCancelled].
//
// `markedBy` is the actor (the assignee or their manager); REQUIRED.
//
// `now` is the injected wall-clock (Pure Domain canon — ADR 0047).
func (r *Reminder) MarkSent(markedBy string, now time.Time) error {
	if err := validateUUIDString("marked-by membership id", strings.TrimSpace(markedBy)); err != nil {
		return err
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	if r.state.IsTerminal() {
		return fmt.Errorf("%w: state=%s; mark-sent not allowed", ErrConflict, r.state)
	}
	r.state = StateSent
	r.sentAt = now.UTC()
	r.markedSentByMembershipID = markedBy
	r.recordEvent(MarkedSentEvent{
		ReminderID:           r.id,
		TenantID:             r.tenantID,
		LeadID:               r.leadID,
		MarkedByMembershipID: markedBy,
		At:                   now.UTC(),
	})
	return nil
}

// Reassign points a PENDING reminder at a new member: the reminder follows its lead to the
// lead's new assignee (ADR 0076 W7). Attribution (created-by) never changes. A sent or
// cancelled reminder is history and returns [ErrConflict].
func (r *Reminder) Reassign(to, by, reason, batchID string, now time.Time) error {
	return r.ReassignAs(to, by, "", reason, batchID, now)
}

// ReassignAs is [Reminder.Reassign] for a move made by a member of the company (by) or by platform
// staff acting for it (actOperatorID, the operator's person, by empty): exactly one (ADR 0077).
func (r *Reminder) ReassignAs(to, by, actOperatorID, reason, batchID string, now time.Time) error {
	if err := validateUUIDString("assignee membership id", strings.TrimSpace(to)); err != nil {
		return err
	}
	mover, err := crmlead.NewMovedBy(by, actOperatorID)
	if err != nil {
		return fmt.Errorf("%w: reassigned-by: %w", ErrInvalid, err)
	}
	by, actOperatorID = mover.Member, mover.Operator
	if err := validateOptionalUUID("batch id", strings.TrimSpace(batchID)); err != nil {
		return err
	}
	if err := r.requirePending("reassign"); err != nil {
		return err
	}
	if r.assignedToMembershipID == to {
		return nil // already there: nothing moved, nothing to record
	}
	// A handover moves the reminder as it stands, on purpose (owner ruling, plan W3 lists 3 fix wave 1, M1):
	//   - one already overdue is in the new owner's follow-ups and Home count at once, because both read the pending
	//     reminders of the owner, not a notice;
	//   - dueNotifiedAt is left alone, so a due notice already raised is not raised again for the new owner: a handover of
	//     hundreds raises no hundreds of notices (the handover has its own single notice, to the new owner).
	// A reminder not yet due still raises its one notice, to whoever holds it then.
	previous := r.assignedToMembershipID
	r.assignedToMembershipID, r.responsibleMembershipID = to, "" // the new assignee is accountable: the stand-in is over
	r.recordEvent(ReassignedEvent{
		ReminderID: r.id, TenantID: r.tenantID, LeadID: r.leadID,
		PreviousAssignee: previous, NewAssignee: to, ReassignedByMembershipID: by, ActOperatorID: actOperatorID,
		Reason: reason, BatchID: batchID, At: now.UTC(),
	})
	return nil
}

// MoveToLead moves a pending reminder of a merged lead to the lead it was merged into, and to that lead's
// owner (to; empty keeps the assignee).
func (r *Reminder) MoveToLead(leadID crmlead.ID, to, by, reason string, now time.Time) error {
	if leadID.IsZero() || by == "" {
		return fmt.Errorf("%w: lead and mover required", ErrInvalid)
	}
	if err := r.requirePending("move"); err != nil {
		return err
	}
	if r.leadID == leadID {
		return nil
	}
	previous, from := r.assignedToMembershipID, r.leadID
	if to != "" && to != previous {
		r.assignedToMembershipID, r.responsibleMembershipID = to, ""
	}
	r.leadID = leadID
	r.recordEvent(ReassignedEvent{
		ReminderID: r.id, TenantID: r.tenantID, LeadID: leadID, FromLeadID: from,
		PreviousAssignee: previous, NewAssignee: r.assignedToMembershipID, ReassignedByMembershipID: by, Reason: reason, At: now.UTC(),
	})
	return nil
}

// Reschedule moves a PENDING reminder to a later time (`to` must be after now), optionally replacing its
// note, and re-arms its due notice: the reminder notifies again at the new time. Rescheduling to the time it
// already has changes nothing and raises nothing. A sent or cancelled reminder is history: [ErrNotPending].
func (r *Reminder) Reschedule(to time.Time, notes *string, by string, now time.Time) error {
	if err := validateUUIDString("rescheduled-by membership id", strings.TrimSpace(by)); err != nil {
		return err
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	if r.state.IsTerminal() {
		return fmt.Errorf("%w: state=%s; reschedule not allowed", ErrNotPending, r.state)
	}
	if to.IsZero() {
		return fmt.Errorf("%w: due time required", ErrInvalid)
	}
	if !to.After(now) {
		return ErrDueInPast
	}
	if notes != nil {
		if err := textlimit.Chars("notes", *notes, notesMaxLen); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	to = to.UTC()
	changed := !to.Equal(r.dueAt)
	if notes != nil && *notes != r.notes {
		r.notes, changed = *notes, true
	}
	if !changed {
		return nil
	}
	from := r.dueAt
	r.dueAt = to
	if !to.Equal(from) {
		r.dueNotifiedAt = time.Time{}
	}
	r.recordEvent(RescheduledEvent{ReminderID: r.id, TenantID: r.tenantID, LeadID: r.leadID, FromDueAt: from, ToDueAt: to, By: by, At: now.UTC()})
	return nil
}

// DueNoticeLead is how long before its due time a reminder's notice is raised.
const DueNoticeLead = 10 * time.Minute

// MarkDueNotified records that the due notice for the current due time was raised, raises it ([DueEvent]) and
// reports whether this call did: false for a reminder that is not pending, is not due within [DueNoticeLead] of
// now (a reschedule moved it since a scan listed it) or was already marked, so a second runner raises nothing.
func (r *Reminder) MarkDueNotified(now time.Time) bool {
	if r.state != StatePending || !r.dueNotifiedAt.IsZero() || r.dueAt.After(now.Add(DueNoticeLead)) {
		return false
	}
	r.dueNotifiedAt = now.UTC()
	r.recordEvent(DueEvent{
		ReminderID: r.id, TenantID: r.tenantID, LeadID: r.leadID,
		AssignedTo: r.assignedToMembershipID, Responsible: r.responsibleMembershipID, Type: r.rtype, DueAt: r.dueAt, At: now.UTC(),
	})
	return true
}

// Repeat makes a PENDING reminder due again at now, so its due notice is raised once more. standIn is as for
// [Reminder.StandInFor]. A sent or cancelled reminder returns [ErrConflict].
func (r *Reminder) Repeat(notes, standIn string, now time.Time) error {
	if err := textlimit.Chars("notes", notes, notesMaxLen); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := r.StandInFor(standIn); err != nil {
		return err
	}
	from := r.dueAt
	r.notes = notes
	r.dueAt = now.UTC()
	r.dueNotifiedAt = time.Time{}
	// The lead's next follow-up and the reports follow the due time. No By: the system moved it.
	r.recordEvent(RescheduledEvent{ReminderID: r.id, TenantID: r.tenantID, LeadID: r.leadID, FromDueAt: from, ToDueAt: r.dueAt, At: r.dueAt})
	return nil
}

// requirePending refuses a change to a sent or cancelled reminder: history stays as it was.
func (r *Reminder) requirePending(op string) error {
	if r.state.IsTerminal() {
		return fmt.Errorf("%w: state=%s; %s not allowed", ErrConflict, r.state, op)
	}
	return nil
}

// StandInFor records who is responsible for a PENDING reminder while its assignee has left (ADR 0076
// L4): the assignee's nearest active manager, "" to clear it (the assignee is active again, or the
// reminder was reassigned). The assignee never changes, so the trail still reads "X's reminder".
// A sent or cancelled reminder is history and returns [ErrConflict].
func (r *Reminder) StandInFor(manager string) error {
	if err := validateOptionalUUID("responsible membership id", strings.TrimSpace(manager)); err != nil {
		return err
	}
	if err := r.requirePending("stand-in"); err != nil {
		return err
	}
	r.responsibleMembershipID = strings.TrimSpace(manager)
	return nil
}

// Cancel transitions the reminder to [StateCancelled]. Refuses when the
// reminder is already in any terminal state.
//
// `reason` is REQUIRED (audit doctrine — data-retention.md); empty
// returns [ErrInvalid].
//
// `now` is the injected wall-clock (Pure Domain canon — ADR 0047).
func (r *Reminder) Cancel(cancelledBy, reason string, now time.Time) error {
	if err := validateUUIDString("cancelled-by membership id", strings.TrimSpace(cancelledBy)); err != nil {
		return err
	}
	if strings.TrimSpace(reason) == "" {
		return fmt.Errorf("%w: cancel reason required for audit", ErrInvalid)
	}
	if err := textlimit.Chars("reason", reason, cancelReasonMaxLen); err != nil { // DB CHECK length() <= 1000 counts characters
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	if r.state.IsTerminal() {
		return fmt.Errorf("%w: state=%s; cancel not allowed", ErrConflict, r.state)
	}
	r.state = StateCancelled
	r.cancelledAt = now.UTC()
	r.cancelledByMembershipID = cancelledBy
	r.cancelReason = reason
	r.recordEvent(CancelledEvent{
		ReminderID:              r.id,
		TenantID:                r.tenantID,
		LeadID:                  r.leadID,
		CancelledByMembershipID: cancelledBy,
		Reason:                  reason,
		At:                      now.UTC(),
	})
	return nil
}

// ----- Event handling -------------------------------------------------------

// PullEvents drains the recorded domain events and returns them. The
// repository calls this once per Save inside the same transaction that
// persists state, then forwards events to the outbox.
func (r *Reminder) PullEvents() []Event {
	if len(r.events) == 0 {
		return nil
	}
	out := r.events
	r.events = nil
	return out
}

func (r *Reminder) recordEvent(e Event) {
	r.events = append(r.events, e)
}

// InBatch records, before the reminder is first stored, the bulk call that creates it: its pending
// [CreatedEvent] names the call (batchID, a UUID the event mapping checks), so the call's reminders group downstream.
func (r *Reminder) InBatch(batchID string) {
	for i, e := range r.events {
		if c, ok := e.(CreatedEvent); ok {
			r.events[i] = c.inBatch(batchID)
		}
	}
}
