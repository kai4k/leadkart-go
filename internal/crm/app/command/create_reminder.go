package command

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrReminderAlreadyExists surfaces when the partial unique index on
// callback / mature-lead pending reminders fires. The HTTP surface maps
// this to 409 Conflict; the subscriber + cron paths swallow it (the
// pending row they wanted already exists, so the post-condition holds).
var ErrReminderAlreadyExists = errors.New("crm: reminder already exists")

// ErrReminderNotFound surfaces when the reminder ID does not exist in
// the caller's tenant scope (RLS-filtered).
var ErrReminderNotFound = errors.New("crm: reminder not found")

// ErrReminderTerminal surfaces when a mutating command targets a
// terminal-state reminder (sent / cancelled).
var ErrReminderTerminal = errors.New("crm: reminder is in a terminal state")

// CreateReminderCommand carries a reminder creation request from the
// HTTP surface, the CallLogged subscriber, or the mature-lead scheduler.
//
// TenantID is the caller's tenant scope (TDL canon per ADR 0062 — flows
// through as an explicit value, not via ctx-tenancy).
//
// Type selects which domain factory runs:
//   - [reminder.TypeCallback]   — SourceCallLogID REQUIRED (UUID).
//   - [reminder.TypeMatureLead] — SourceCallLogID + CreatedBy left empty.
//   - [reminder.TypeManual]     — CreatedByMembershipID REQUIRED.
//   - [reminder.TypeFirstCall]  — system-created; no creator, no source call.
type CreateReminderCommand struct {
	TenantID               tenant.ID
	LeadID                 crmlead.ID
	AssignedToMembershipID string
	// ResponsibleMembershipID names who stands in while the assignee has left (ADR 0076 L4): the
	// mature-lead scan sets it to the assignee's effective manager. Empty = the assignee is active.
	ResponsibleMembershipID string
	CreatedByMembershipID   string
	SourceCallLogID         string
	Type                    reminder.Type
	DueAt                   time.Time
	Notes                   string
	// ID, when set, is the reminder's id: a caller that must be replay-safe derives it from what it creates (the
	// imported lead's next follow-up), so a redelivery meets the primary key and creates nothing twice.
	ID reminder.ID
	// PreferLeadOwner makes the reminder the lead's current owner's, read under the lead's row lock, with
	// AssignedToMembershipID the fallback when the lead has no owner. False: AssignedToMembershipID as given.
	PreferLeadOwner bool
	// BatchID is the bulk call creating the reminder (a UUID); empty for a single one. Its event names the call.
	BatchID string
	// OnlyAssignedTo, when set, limits the command to a lead assigned to this
	// membership: any other lead does not exist for the caller (ErrLeadNotFound).
	// A team scope (ADR 0075) lists several memberships. nil means unrestricted
	// (read_all callers, operators, system callers).
	OnlyAssignedTo []string
}

// CreateReminderResult returns the new reminder ID + an
// `AlreadyExisted` flag the subscriber / cron callers use to short-
// circuit the duplicate path without retry.
type CreateReminderResult struct {
	ReminderID     reminder.ID
	AlreadyExisted bool
}

// CreateReminderHandler runs the reminder-creation flow. Verifies the
// parent lead exists in the caller's tenant before constructing the
// aggregate (so a typo'd lead_id surfaces as 404 not a hard FK error).
type CreateReminderHandler struct {
	leads         crmlead.Repository
	reminders     reminder.Repository
	uow           pg.TenantUnitOfWork
	now           func() time.Time
	newReminderID func() reminder.ID
}

// NewCreateReminderHandler wires the handler.
//
// newReminderID is the reminder ID factory per the
// `TestArch_HandlersInjectIDFactory` discipline. Production passes
// `func() reminder.ID { return reminder.ID(ids.NewV7().String()) }`;
// tests inject a deterministic counter.
func NewCreateReminderHandler(
	leads crmlead.Repository,
	reminders reminder.Repository,
	uow pg.TenantUnitOfWork,
	now func() time.Time,
	newReminderID func() reminder.ID,
) CreateReminderHandler {
	if leads == nil {
		panic("command: NewCreateReminderHandler leads repository required")
	}
	if reminders == nil {
		panic("command: NewCreateReminderHandler reminders repository required")
	}
	if newReminderID == nil {
		panic("command: NewCreateReminderHandler newReminderID required")
	}
	if uow == nil {
		panic("command: NewCreateReminderHandler uow required")
	}
	if now == nil {
		panic("command: NewCreateReminderHandler now required")
	}
	return CreateReminderHandler{
		leads:         leads,
		reminders:     reminders,
		uow:           uow,
		now:           now,
		newReminderID: newReminderID,
	}
}

// Handle persists the reminder + emits the V1 event via the repository's
// outbox drain.
//
// On a partial-unique-index collision the handler returns
// (result with AlreadyExisted=true + the EXISTING reminder's ID when
// resolvable, or a zero ID + AlreadyExisted=true otherwise) + a nil
// error — the subscriber / cron caller ACKs the duplicate.
func (h CreateReminderHandler) Handle(ctx context.Context, cmd CreateReminderCommand) (CreateReminderResult, error) {
	if cmd.TenantID.IsZero() {
		return CreateReminderResult{}, errors.New("crm create_reminder: tenant id required")
	}
	if cmd.LeadID.IsZero() {
		return CreateReminderResult{}, errors.New("crm create_reminder: lead id required")
	}
	if cmd.AssignedToMembershipID == "" {
		return CreateReminderResult{}, errors.New("crm create_reminder: assigned-to membership id required")
	}
	if !cmd.Type.IsValid() {
		return CreateReminderResult{}, fmt.Errorf("crm create_reminder: type %q invalid", cmd.Type)
	}
	if cmd.DueAt.IsZero() {
		return CreateReminderResult{}, errors.New("crm create_reminder: due_at required")
	}

	// The lead's existence and scope are checked inside the SAME tenant
	// transaction as the insert (UpdateByID locks the lead row), so a
	// concurrent reassignment cannot slip between the check and the write.
	// A typo'd lead_id surfaces as 404 rather than as a hard FK error.
	var r *reminder.Reminder
	var leadOwner string
	err := h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		if err := h.leads.UpdateByID(ctx, cmd.TenantID, cmd.LeadID, func(l *crmlead.CrmLead) (bool, error) {
			if !leadInScope(l, cmd.OnlyAssignedTo) {
				return false, crmlead.ErrNotFound
			}
			if l.Stage() == crmlead.StageLost {
				return false, crmlead.ErrTerminal // losing a lead ends its follow-ups for good; a converted lead keeps its own
			}
			leadOwner = l.AssigneeMembershipID() // read under the lead's row lock: the worklist's read model of the new reminder
			return false, nil                    // a guard, nothing to persist
		}); err != nil {
			return err
		}
		// Built only once the lead is known to be in scope: a lead outside the
		// caller's scope is a 404 whatever else is wrong with the request.
		var err error
		if cmd.PreferLeadOwner {
			cmd.AssignedToMembershipID = cmp.Or(leadOwner, cmd.AssignedToMembershipID)
		}
		if r, err = buildReminder(cmp.Or(cmd.ID, h.newReminderID()), cmd, h.now()); err != nil {
			return fmt.Errorf("crm create_reminder: factory: %w", err)
		}
		r.ProjectLeadOwner(leadOwner)
		r.InBatch(cmd.BatchID)
		if cmd.ResponsibleMembershipID != "" {
			if err = r.StandInFor(cmd.ResponsibleMembershipID); err != nil {
				return fmt.Errorf("crm create_reminder: stand-in: %w", err)
			}
		}
		// A unique violation aborts the transaction, so a duplicate leaves the
		// closure as an error (rolling back) and is turned into the success
		// path below.
		if err := h.reminders.Add(ctx, r); err != nil {
			if errors.Is(err, reminder.ErrAlreadyExists) {
				return err
			}
			return fmt.Errorf("crm create_reminder: persist: %w", err)
		}
		return nil
	})
	switch {
	case errors.Is(err, crmlead.ErrNotFound):
		return CreateReminderResult{}, ErrLeadNotFound
	case errors.Is(err, crmlead.ErrTerminal):
		return CreateReminderResult{}, ErrLeadTerminal
	case errors.Is(err, reminder.ErrAlreadyExists):
		// For mature-lead the scheduler can probe the existing row;
		// for callback the subscriber needs neither — the partial
		// unique guarantees AT MOST ONE pending row, so the
		// already-existed branch is the success path.
		return CreateReminderResult{AlreadyExisted: true}, nil
	case err != nil:
		return CreateReminderResult{}, err
	}
	return CreateReminderResult{ReminderID: r.ID()}, nil
}

func buildReminder(id reminder.ID, cmd CreateReminderCommand, now time.Time) (*reminder.Reminder, error) {
	switch cmd.Type {
	case reminder.TypeCallback:
		return reminder.NewCallbackReminder(
			id, cmd.TenantID, cmd.LeadID,
			cmd.AssignedToMembershipID, cmd.CreatedByMembershipID,
			cmd.SourceCallLogID, cmd.DueAt, cmd.Notes, now,
		)
	case reminder.TypeMatureLead:
		return reminder.NewMatureLeadReminder(
			id, cmd.TenantID, cmd.LeadID,
			cmd.AssignedToMembershipID, cmd.DueAt, cmd.Notes, now,
		)
	case reminder.TypeManual:
		return reminder.NewManualReminder(
			id, cmd.TenantID, cmd.LeadID,
			cmd.AssignedToMembershipID, cmd.CreatedByMembershipID,
			cmd.DueAt, cmd.Notes, now,
		)
	case reminder.TypeFirstCall:
		return reminder.NewFirstCallReminder(id, cmd.TenantID, cmd.LeadID, cmd.AssignedToMembershipID, cmd.DueAt, cmd.Notes, now)
	default:
		return nil, fmt.Errorf("crm create_reminder: unhandled type %q", cmd.Type)
	}
}
