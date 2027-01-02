package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// ErrLeadNotFound surfaces when the lead ID does not exist in the
// caller's tenant scope (RLS-filtered).
var ErrLeadNotFound = errors.New("crm: lead not found")

// ErrLeadTerminal surfaces when a mutating command targets a lead in a
// terminal stage (converted / lost). Assigning is never one of them (W6).
var ErrLeadTerminal = errors.New("crm: lead is in a terminal stage")

// ErrLeadNotLost surfaces when a reopen targets a lead that is not lost.
var ErrLeadNotLost = errors.New("crm: lead is not lost")

// ErrLeadMoved surfaces when the lead no longer sits with [AssignLeadCommand.ExpectedAssignee]:
// a concurrent assignment won.
var ErrLeadMoved = errors.New("crm: lead moved to another assignee")

// AssignLeadCommand carries a manual-assignment request. AssignedBy is
// the actor (manager / admin) issuing the change; AssigneeMembershipID
// is the new owner.
//
// TenantID is the caller's tenant scope (TDL canon per ADR 0062 —
// flows through as an explicit value, not via ctx-tenancy).
type AssignLeadCommand struct {
	TenantID               tenancy.ID
	LeadID                 crmlead.ID
	AssigneeMembershipID   string
	AssignedByMembershipID string
	// ActOperatorID is the platform person behind a move made by platform staff, who has no member of
	// this company to stamp (a leaver's handover started by staff, ADR 0077): the history row names
	// the operator and no member, never the leaver. Set only when AssignedByMembershipID is empty.
	ActOperatorID string
	Reason        string
	// OnlyAssignedTo, when set, limits the command to a lead assigned to this
	// membership: any other lead does not exist for the caller (ErrLeadNotFound).
	// A team scope (ADR 0075) lists several memberships. nil means unrestricted
	// (read_all callers, operators, system callers).
	OnlyAssignedTo []string
	// Scope is the caller's lead scope: the target must pass [assigneeRule] inside it (ADR 0076
	// W5: active and inside the actor's scope). The check runs after the lead's own scope check,
	// so an out-of-scope lead answers ErrLeadNotFound before a bad target answers
	// ErrAssigneeNotEligible (W2). It is never skipped: the zero Scope assigns to nobody.
	Scope leadscope.Scope
	// BatchID, when set, stamps the history row with the bulk call that wrote it (L6).
	BatchID string
	// Handover marks the bulk call as a leaver's hand-over (BatchID is its id, ADR 0077): the event
	// says so, and the receiver is told by the hand-over's own digest (LVR-M9).
	Handover bool
	// ExpectedAssignee, when set, is who the caller selected the lead from (the bulk call's
	// "everything member A holds"): a lead that moved since is [ErrLeadMoved], not overridden.
	ExpectedAssignee string
	// OnlyIfUnassigned limits the command to a lead nobody holds and no named owner is awaited for (lane OW): one that has an owner is left as it is, with no history row and no event
	// (the distribution rules assign a new lead only if a person did not first).
	OnlyIfUnassigned bool
}

// assigneeEligibility answers whether member may receive a lead from the caller.
type assigneeEligibility func(ctx context.Context, member string) (bool, error)

// CurrentMemberChecker answers whether a member is still with the company (Active or Inactive, not
// Left, ADR 0079): the half of the W5
// rule the whole-company scope needs (the scope does not enumerate the company).
type CurrentMemberChecker interface {
	IsCurrentMember(ctx context.Context, tenantID tenancy.ID, memberID string) (bool, error)
}

// assigneeRule is THE W5 eligibility rule (ADR 0076): inside a restricted scope a member of the
// caller's team who has not left; for the whole company any member who has not left. An inactive
// member stays assignable (ADR 0079). The zero scope assigns to
// nobody, and a nil members answers an error, never "eligible": the rule fails closed.
func assigneeRule(members CurrentMemberChecker, scope leadscope.Scope, tid tenancy.ID) assigneeEligibility {
	return func(ctx context.Context, member string) (bool, error) {
		if !scope.Unrestricted() {
			return scope.MayAssignTo(member), nil
		}
		if members == nil {
			return false, errors.New("crm: no member directory wired")
		}
		current, err := members.IsCurrentMember(ctx, tenancy.ID(tid), member)
		if err != nil {
			return false, fmt.Errorf("crm: look up assignee: %w", err)
		}
		return current, nil
	}
}

// ErrAssigneeNotEligible surfaces when the target is unknown, left or outside the
// actor's scope: one answer for all three (ADR 0076 W5), so nothing leaks.
var ErrAssigneeNotEligible = errors.New("crm: assignee not eligible")

// AssignLeadResult returns the persisted assignment-history row ID for
// the caller (audit cross-ref).
type AssignLeadResult struct {
	AssignmentID assignmenthistory.ID
}

// AssignLeadHandler runs the manual-assignment flow. Atomically updates
// the lead's current assignee AND writes an assignment-history row in
// the same UoW transaction per ADR 0060 — partial failure rolls back
// both.
type AssignLeadHandler struct {
	leads     crmlead.Repository
	history   assignmenthistory.Repository
	reminders reminder.Repository
	uow       pg.UnitOfWork
	members   CurrentMemberChecker
	now       func() time.Time
	newHistID func() assignmenthistory.ID
}

// NewAssignLeadHandler wires the handler against domain interfaces +
// the UoW primitive. members is required: the W5 check on the target is never optional
// (integration item 3, the shape of RG2-M5's create).
//
// newHistID is the assignment-history ID factory per the
// `TestArch_HandlersInjectIDFactory` discipline. Production passes
// `func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) }`;
// tests inject a deterministic counter so the minted ID is pinnable.
func NewAssignLeadHandler(leads crmlead.Repository, history assignmenthistory.Repository, reminders reminder.Repository, uow pg.UnitOfWork, members CurrentMemberChecker, now func() time.Time, newHistID func() assignmenthistory.ID) AssignLeadHandler {
	if leads == nil {
		panic("command: NewAssignLeadHandler leads repository required")
	}
	if history == nil {
		panic("command: NewAssignLeadHandler history repository required")
	}
	if reminders == nil {
		panic("command: NewAssignLeadHandler reminders repository required")
	}
	if uow == nil {
		panic("command: NewAssignLeadHandler uow required")
	}
	if members == nil {
		panic("command: NewAssignLeadHandler members required")
	}
	if newHistID == nil {
		panic("command: NewAssignLeadHandler newHistID required")
	}
	if now == nil {
		panic("command: NewAssignLeadHandler now required")
	}
	return AssignLeadHandler{leads: leads, history: history, reminders: reminders, uow: uow, members: members, now: now, newHistID: newHistID}
}

func validateAssign(cmd AssignLeadCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("crm assign: tenant id required")
	}
	if cmd.LeadID.IsZero() {
		return errors.New("crm assign: lead id required")
	}
	if cmd.AssigneeMembershipID == "" {
		return errors.New("crm assign: assignee membership id required")
	}
	if cmd.AssignedByMembershipID == "" && cmd.ActOperatorID == "" {
		return errors.New("crm assign: assigned-by membership id (or the operator's person id) required")
	}
	return nil
}

// Handle performs the assignment + audit write + reminder hand-over in one transaction.
func (h AssignLeadHandler) Handle(ctx context.Context, cmd AssignLeadCommand) (AssignLeadResult, error) {
	if err := validateAssign(cmd); err != nil {
		return AssignLeadResult{}, err
	}
	now := h.now()
	eligible := assigneeRule(h.members, cmd.Scope, cmd.TenantID)
	var out AssignLeadResult
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		var err error
		out, err = h.assignWithinTx(ctx, cmd, eligible, now)
		return err
	})
	return out, mapAssignError(err)
}

func mapAssignError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, crmlead.ErrNotFound):
		return ErrLeadNotFound
	default:
		return err
	}
}

// assignWithinTx is the one assignment: scope check, target check (eligible, never nil), the
// lead, its history row and its pending reminders. It must run inside a tenant transaction; the
// bulk call runs it once per lead inside its own single transaction, with the target already
// checked once for the whole call.
func (h AssignLeadHandler) assignWithinTx(ctx context.Context, cmd AssignLeadCommand, eligible assigneeEligibility, now time.Time) (AssignLeadResult, error) {
	var captured struct {
		previous string
		noop     bool
	}
	err := h.leads.UpdateByID(ctx, cmd.TenantID, cmd.LeadID, func(l *crmlead.CrmLead) (bool, error) {
		if !leadInScope(l, cmd.OnlyAssignedTo) {
			return false, crmlead.ErrNotFound
		}
		captured.previous = l.AssigneeMembershipID()
		if cmd.OnlyIfUnassigned && (captured.previous != "" || !l.PendingOwner().IsZero()) {
			captured.noop = true
			return false, nil
		}
		if cmd.ExpectedAssignee != "" && captured.previous != cmd.ExpectedAssignee {
			return false, ErrLeadMoved
		}
		if l.AssigneeMembershipID() != cmd.AssigneeMembershipID {
			ok, err := eligible(ctx, cmd.AssigneeMembershipID)
			if err != nil {
				return false, fmt.Errorf("crm assign: assignee eligibility: %w", err)
			}
			if !ok {
				return false, ErrAssigneeNotEligible
			}
		}
		move := l.AssignInBatchAs
		if cmd.Handover {
			move = l.HandOverAs
		}
		if err := move(cmd.AssigneeMembershipID, cmd.AssignedByMembershipID, cmd.ActOperatorID, cmd.Reason, cmd.BatchID, now); err != nil {
			return false, err
		}
		// idempotent self-assignment: aggregate emitted no event.
		if l.AssigneeMembershipID() == captured.previous {
			captured.noop = true
			return false, nil
		}
		return true, nil
	})
	if err != nil || captured.noop {
		return AssignLeadResult{}, err
	}
	entry, err := assignmenthistory.NewAs(
		h.newHistID(),
		cmd.TenantID,
		cmd.LeadID,
		captured.previous,
		cmd.AssigneeMembershipID,
		cmd.AssignedByMembershipID,
		cmd.ActOperatorID,
		cmd.Reason,
		now,
		now,
	)
	if err != nil {
		return AssignLeadResult{}, fmt.Errorf("crm assign: history factory: %w", err)
	}
	if cmd.BatchID != "" {
		if entry, err = entry.InBatch(cmd.BatchID); err != nil {
			return AssignLeadResult{}, fmt.Errorf("crm assign: history batch: %w", err)
		}
	}
	if err := h.history.Add(ctx, entry); err != nil {
		return AssignLeadResult{}, fmt.Errorf("crm assign: history persist: %w", err)
	}
	if err := h.moveReminders(ctx, cmd, captured.previous, now); err != nil {
		return AssignLeadResult{}, err
	}
	return AssignLeadResult{AssignmentID: entry.ID()}, nil
}

// moveReminders is ADR 0076 W7: the previous assignee's pending reminders on this lead follow
// it to the new assignee, in the assignment's transaction. A lead with no previous assignee
// has only a reorder reminder to move: the one a lead distributor was holding.
func (h AssignLeadHandler) moveReminders(ctx context.Context, cmd AssignLeadCommand, from string, now time.Time) error {
	tenantID, leadID, to := cmd.TenantID, cmd.LeadID, cmd.AssigneeMembershipID
	filter := reminder.PendingFilter{LeadID: leadID, AssigneeMembershipID: from}
	if from == "" {
		filter.Type = reminder.TypeMatureLead
	}
	// Page with an ADVANCING keyset cursor, never from page one again: the loop ends after at
	// most ceil(n / page) passes whatever the list can see of the moves made so far, and the list
	// joins this transaction (the adapter reads on the ambient tx), so no second connection is held.
	var cursor pagination.Cursor
	for {
		page, err := h.reminders.ListPagePending(ctx, tenantID, filter, cursor, pagination.MaxPageSize)
		if err != nil {
			return fmt.Errorf("crm assign: list the previous assignee's reminders: %w", err)
		}
		for _, rem := range page.Items {
			if err := h.reminders.UpdateByID(ctx, tenantID, rem.ID(), func(r *reminder.Reminder) (bool, error) {
				if r.State().IsTerminal() || (from != "" && r.AssignedToMembershipID() != from) || r.AssignedToMembershipID() == to {
					return false, nil // finished or moved since the list: nothing to move, never a failure
				}
				return true, r.ReassignAs(to, cmd.AssignedByMembershipID, cmd.ActOperatorID, cmd.Reason, cmd.BatchID, now)
			}); err != nil {
				return fmt.Errorf("crm assign: move reminder %s: %w", rem.ID(), err)
			}
		}
		if !page.HasMore {
			return nil
		}
		next, err := pagination.Decode(page.NextCursor, pagination.BindTenant(pagination.ListCrmPendingReminders, tenantID))
		if err != nil {
			return fmt.Errorf("crm assign: reminder page cursor: %w", err)
		}
		if next == (pagination.Cursor{}) {
			return fmt.Errorf("crm assign: reminder page cursor: %w", pagination.ErrInvalidCursor) // never loop on a page that cannot advance
		}
		cursor = next
	}
}
