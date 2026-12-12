package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/handover"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// OutboxEnqueuer writes integration events no aggregate carries, in the active unit of work.
type OutboxEnqueuer interface {
	EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error
}

// HeldReminder is a pending reminder a leaver holds on a lead someone else owns, with that owner.
type HeldReminder struct {
	ID        reminder.ID
	LeadOwner string
}

// HandoverLeadReads are the reads a hand-over of leads needs (ADR 0077), each one statement.
type HandoverLeadReads interface {
	// LeadLoads is every member's open leads and when a lead was last given to them, in one read.
	LeadLoads(ctx context.Context, tenantID tenant.ID, members []string) (map[string]handover.Load, error)
	// LeadBatch is what the batch's history rows took from the leaver so far (see [handover.Batch]).
	LeadBatch(ctx context.Context, tenantID tenant.ID, batchID, from string, receivers []string) (handover.Batch, error)
	// LeadsLeftWith is what stayed with the member: every lead they hold and their pending reminders on
	// a lead someone else (or nobody) holds.
	LeadsLeftWith(ctx context.Context, tenantID tenant.ID, member string) (int, error)
	// RemindersOnOthersLeads is up to limit of the member's pending reminders on a lead someone else
	// holds, with that lead's holder (no cursor: a moved reminder drops out of the next read).
	RemindersOnOthersLeads(ctx context.Context, tenantID tenant.ID, member string, limit int) ([]HeldReminder, error)
}

// LeadWorkAuthorizer answers whether a member holds the permission to work leads (crm.leads.manage)
// now: identity owns permissions, the composition root binds it (ADR 0077, LVR-I6).
type LeadWorkAuthorizer interface {
	MayWorkLeads(ctx context.Context, tenantID tenant.ID, member string) (bool, error)
}

// MemberHandoverCommand moves every lead a deactivated member holds, as the plan their deactivation
// carried (ADR 0077). Reach is the deactivating caller's lead scope: no receiver outside it.
type MemberHandoverCommand struct {
	TenantID tenant.ID
	Plan     handover.Plan
	Reach    leadscope.Input
	At       time.Time
}

// followerPage bounds one read of the reminders that follow their lead's owner.
const followerPage = 200

// MemberHandoverHandler runs the hand-over of a leaver's leads through [handover.Run]: the receiver
// chain, the replay rule and the counts are the shared ones; this handler is the CRM's [handover.Mover].
// It reports the outcome on the outbox.
type MemberHandoverHandler struct {
	bulk      BulkAssignLeadsHandler
	reads     HandoverLeadReads
	reminders reminder.Repository
	perms     LeadWorkAuthorizer
	team      TeamReader
	uow       pg.UnitOfWork
	enqueuer  OutboxEnqueuer
	now       func() time.Time
}

// MemberHandoverDeps are the handler's collaborators.
type MemberHandoverDeps struct {
	Bulk      BulkAssignLeadsHandler
	Reads     HandoverLeadReads
	Reminders reminder.Repository
	Perms     LeadWorkAuthorizer
	// Team is the reporting tree a team-scoped caller's reach is resolved over.
	Team     TeamReader
	UoW      pg.UnitOfWork
	Enqueuer OutboxEnqueuer
	Now      func() time.Time
}

// NewMemberHandoverHandler wires the handler. Every collaborator but Now is required.
func NewMemberHandoverHandler(d MemberHandoverDeps) MemberHandoverHandler {
	if d.Reads == nil || d.Reminders == nil || d.Perms == nil || d.Team == nil || d.UoW == nil || d.Enqueuer == nil {
		panic("command: NewMemberHandoverHandler reads, reminders, permissions, team, uow and enqueuer required")
	}
	if d.Now == nil {
		panic("command: NewMemberHandoverHandler now required")
	}
	return MemberHandoverHandler{bulk: d.Bulk, reads: d.Reads, reminders: d.Reminders, perms: d.Perms, team: d.Team, uow: d.UoW, enqueuer: d.Enqueuer, now: d.Now}
}

// Handle hands the leads on and records the outcome. A plan that cannot be stamped, a receiver who
// cannot take the work and a chain where nobody may each end in a result (fallback, what is left),
// never in a retry.
func (h MemberHandoverHandler) Handle(ctx context.Context, cmd MemberHandoverCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("crm member handover: tenant required")
	}
	in := cmd.Reach
	in.MembershipID = cmd.Plan.RequestedBy
	var subtree []hierarchy.Node
	if root := in.TeamRoot(); root != "" {
		nodes, err := h.team.Subtree(ctx, tenancy.ID(cmd.TenantID.String()), root)
		if err != nil {
			return fmt.Errorf("crm member handover: caller's scope: %w", err)
		}
		subtree = nodes
	}
	scope := leadscope.Resolve(in, subtree)
	out, err := handover.Run(ctx, cmd.Plan, leadMover{h: h, tid: cmd.TenantID, plan: cmd.Plan, scope: scope})
	if err != nil {
		return fmt.Errorf("crm member handover: %w", err)
	}
	tid, from, to, err := handover.ResultIDs(cmd.TenantID.String(), cmd.Plan.From, out.Receiver)
	if err != nil {
		return err
	}
	hid, err := uuid.Parse(cmd.Plan.ID)
	if err != nil {
		return fmt.Errorf("crm member handover: handover id: %w", err)
	}
	ev := integrationevents.CrmLeadsHandedOverV1{
		HandoverID: hid, TenantIDClaim: tid, FromMembershipID: from, TargetMembershipID: to,
		Chosen: out.Chosen, Assigned: out.Assigned, Remaining: out.Remaining, OccurredAtUTC: cmd.At.UTC(),
	}
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.enqueuer.EnqueueInTx(ctx, ev)
	})
}

// leadMover is the CRM's [handover.Mover] for one plan.
type leadMover struct {
	h     MemberHandoverHandler
	tid   tenant.ID
	plan  handover.Plan
	scope leadscope.Scope
}

// MayReceive is the W5 target rule inside the caller's scope (still with the company, in scope) and the permission to
// work leads, both read now: a receiver who lost either since the plan takes nothing (LVR-I6).
func (m leadMover) MayReceive(ctx context.Context, member string) (bool, error) {
	ok, err := assigneeRule(m.h.bulk.assign.members, m.scope, m.tid)(ctx, member)
	if err != nil || !ok {
		return false, err
	}
	return m.h.perms.MayWorkLeads(ctx, m.tid, member)
}

func (m leadMover) Loads(ctx context.Context, members []string) (map[string]handover.Load, error) {
	return m.h.reads.LeadLoads(ctx, m.tid, members)
}

func (m leadMover) Batch(ctx context.Context, receivers []string) (handover.Batch, error) {
	return m.h.reads.LeadBatch(ctx, m.tid, m.plan.ID, m.plan.From, receivers)
}

func (m leadMover) MoveSome(ctx context.Context, receiver string) (int, int, error) {
	res, err := m.h.bulk.Handle(ctx, BulkAssignLeadsCommand{
		TenantID: m.tid, ToAssignee: receiver, ActedBy: m.plan.RequestedBy, ActOperatorID: m.plan.OperatorPersonID, Reason: m.plan.Reason,
		FromAssignee: m.plan.From, Scope: m.scope, BatchID: m.plan.ID, Handover: true,
	})
	if errors.Is(err, ErrAssigneeNotEligible) {
		return 0, 0, handover.ErrIneligible
	}
	return res.Assigned, res.Remaining, err
}

// MoveFollowers hands the leaver's pending reminders on a lead someone else owns to that lead's owner
// (LVR-I7), stamped like the rest of the hand-over and in its batch. One transaction per page.
func (m leadMover) MoveFollowers(ctx context.Context) error {
	now := m.h.now()
	for {
		page, err := m.h.reads.RemindersOnOthersLeads(ctx, m.tid, m.plan.From, followerPage)
		if err != nil {
			return fmt.Errorf("crm member handover: reminders on others' leads: %w", err)
		}
		moved := 0
		if err := m.h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
			for _, held := range page {
				if err := m.h.reminders.UpdateByID(ctx, m.tid, held.ID, func(r *reminder.Reminder) (bool, error) {
					if r.State().IsTerminal() || r.AssignedToMembershipID() != m.plan.From {
						return false, nil // finished or moved since the read
					}
					moved++
					return true, r.ReassignAs(held.LeadOwner, m.plan.RequestedBy, m.plan.OperatorPersonID, m.plan.Reason, m.plan.ID, now)
				}); err != nil {
					return fmt.Errorf("move reminder %s: %w", held.ID, err)
				}
			}
			return nil
		}); err != nil {
			return fmt.Errorf("crm member handover: %w", err)
		}
		if len(page) < followerPage || moved == 0 {
			return nil // the last page, or one that moved nothing (it would be read again): done
		}
	}
}

func (m leadMover) Left(ctx context.Context) (int, error) {
	return m.h.reads.LeadsLeftWith(ctx, m.tid, m.plan.From)
}
