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
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/leadkart/leadkart-go/internal/tasks/integrationevents"
)

// OutboxEnqueuer writes integration events no aggregate carries, in the active unit of work.
type OutboxEnqueuer interface {
	EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error
}

// HeldTask is an open task a leaver holds on a lead someone else owns, with that owner.
type HeldTask struct {
	ID        workitem.ID
	LeadOwner string
}

// HandoverTaskReads are the reads a hand-over of open tasks needs (ADR 0077), each one statement.
type HandoverTaskReads interface {
	// TaskLoads is every member's open tasks and when a task was last given to them, in one read.
	TaskLoads(ctx context.Context, tenantID tenant.ID, members []string) (map[string]handover.Load, error)
	// TaskBatch is what the batch's history rows took from the leaver so far (see [handover.Batch]).
	TaskBatch(ctx context.Context, tenantID tenant.ID, batchID, from string, receivers []string) (handover.Batch, error)
	// TasksLeftWith is what stayed with the member that a hand-over of tasks answers for: open tasks
	// on no lead, or on a lead someone else holds (a task on a lead they hold follows that lead).
	TasksLeftWith(ctx context.Context, tenantID tenant.ID, member string) (int, error)
	// TasksOnOthersLeads is up to limit of the member's open tasks on a lead someone else owns, with that
	// owner (no cursor: a moved task drops out of the next read).
	TasksOnOthersLeads(ctx context.Context, tenantID tenant.ID, member string, limit int) ([]HeldTask, error)
}

// TaskWorkAuthorizer answers whether a member holds the permission to work tasks
// (tasks.work_items.manage) now: identity owns permissions, the composition root binds it (LVR-I6).
type TaskWorkAuthorizer interface {
	MayWorkTasks(ctx context.Context, tenantID tenant.ID, member string) (bool, error)
}

// MemberHandoverCommand moves every open task a deactivated member holds, as the plan their
// deactivation carried (ADR 0077). Reach is the deactivating caller's task scope.
type MemberHandoverCommand struct {
	TenantID tenant.ID
	Plan     handover.Plan
	Reach    leadscope.Input
	At       time.Time
}

// followerPage bounds one read of the tasks that follow their lead's owner.
const followerPage = 200

// MemberHandoverHandler hands a leaver's open tasks over through [handover.Run] (this handler is the
// Tasks [handover.Mover]) and reports the outcome on the outbox. A task on a lead the leaver holds
// follows that lead (crm.lead_assigned.v1); one on a lead someone else holds follows that lead's owner.
type MemberHandoverHandler struct {
	bulk     BulkReassignWorkItemsHandler
	repo     workitem.Repository
	reads    HandoverTaskReads
	perms    TaskWorkAuthorizer
	team     TeamReader
	uow      pg.UnitOfWork
	enqueuer OutboxEnqueuer
	now      func() time.Time
}

// MemberHandoverDeps are the handler's collaborators.
type MemberHandoverDeps struct {
	Bulk  BulkReassignWorkItemsHandler
	Repo  workitem.Repository
	Reads HandoverTaskReads
	Perms TaskWorkAuthorizer
	// Team is the reporting tree a team-scoped caller's reach is resolved over.
	Team     TeamReader
	UoW      pg.UnitOfWork
	Enqueuer OutboxEnqueuer
	Now      func() time.Time
}

// NewMemberHandoverHandler wires the handler. Every collaborator but Now is required.
func NewMemberHandoverHandler(d MemberHandoverDeps) MemberHandoverHandler {
	if d.Repo == nil || d.Reads == nil || d.Perms == nil || d.Team == nil || d.UoW == nil || d.Enqueuer == nil {
		panic("command: NewMemberHandoverHandler repo, reads, permissions, team, uow and enqueuer required")
	}
	if d.Now == nil {
		panic("command: NewMemberHandoverHandler now required")
	}
	return MemberHandoverHandler{bulk: d.Bulk, repo: d.Repo, reads: d.Reads, perms: d.Perms, team: d.Team, uow: d.UoW, enqueuer: d.Enqueuer, now: d.Now}
}

// Handle hands the tasks on and records the outcome; every refusal ends in a result, never a retry.
func (h MemberHandoverHandler) Handle(ctx context.Context, cmd MemberHandoverCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("tasks member handover: tenant required")
	}
	in := cmd.Reach
	in.MembershipID = cmd.Plan.RequestedBy
	var subtree []hierarchy.Node
	if root := in.TeamRoot(); root != "" {
		nodes, err := h.team.Subtree(ctx, tenancy.ID(cmd.TenantID.String()), root)
		if err != nil {
			return fmt.Errorf("tasks member handover: caller's scope: %w", err)
		}
		subtree = nodes
	}
	scope := leadscope.Resolve(in, subtree)
	out, err := handover.Run(ctx, cmd.Plan, taskMover{h: h, tid: cmd.TenantID, plan: cmd.Plan, scope: scope})
	if err != nil {
		return fmt.Errorf("tasks member handover: %w", err)
	}
	tid, from, to, err := handover.ResultIDs(cmd.TenantID.String(), cmd.Plan.From, out.Receiver)
	if err != nil {
		return err
	}
	hid, err := uuid.Parse(cmd.Plan.ID)
	if err != nil {
		return fmt.Errorf("tasks member handover: handover id: %w", err)
	}
	ev := integrationevents.WorkItemsHandedOverV1{
		HandoverID: hid, TenantIDClaim: tid, FromMembershipID: from, TargetMembershipID: to,
		Chosen: out.Chosen, Assigned: out.Assigned, Remaining: out.Remaining, OccurredAtUTC: cmd.At.UTC(),
	}
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.enqueuer.EnqueueInTx(ctx, ev)
	})
}

// taskMover is the Tasks [handover.Mover] for one plan.
type taskMover struct {
	h     MemberHandoverHandler
	tid   tenant.ID
	plan  handover.Plan
	scope leadscope.Scope
}

// MayReceive is the reassignment's target rule inside the caller's scope (active, in scope) and the
// permission to work tasks, both read now (LVR-I6, LVR-I9).
func (m taskMover) MayReceive(ctx context.Context, member string) (bool, error) {
	err := checkAssignee(ctx, m.h.bulk.reassign.memberships, m.tid, member, m.scope.MayAssignTo)
	if isIneligible(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return m.h.perms.MayWorkTasks(ctx, m.tid, member)
}

func (m taskMover) Loads(ctx context.Context, members []string) (map[string]handover.Load, error) {
	return m.h.reads.TaskLoads(ctx, m.tid, members)
}

func (m taskMover) Batch(ctx context.Context, receivers []string) (handover.Batch, error) {
	return m.h.reads.TaskBatch(ctx, m.tid, m.plan.ID, m.plan.From, receivers)
}

func (m taskMover) MoveSome(ctx context.Context, receiver string) (int, int, error) {
	res, err := m.h.bulk.Handle(ctx, BulkReassignWorkItemsCommand{
		TenantID: m.tid, ToAssignee: receiver, ActedBy: m.plan.RequestedBy, ActOperatorID: m.plan.OperatorPersonID, Reason: m.plan.Reason,
		FromAssignee: m.plan.From, BatchID: m.plan.ID, MayAssignTo: m.scope.MayAssignTo,
		WithoutLead: true, // a lead's tasks follow the lead (crm.lead_assigned.v1) or its owner (MoveFollowers): one owner moves them, never two
	})
	if isIneligible(err) {
		return 0, 0, handover.ErrIneligible
	}
	return res.Assigned, res.Remaining, err
}

// MoveFollowers hands the leaver's open tasks on a lead someone else owns to that lead's owner (LVR-I7),
// stamped like the rest of the hand-over and in its batch; a task that changed hands since the read is
// left alone. One transaction per task (the Tasks bulk rule).
func (m taskMover) MoveFollowers(ctx context.Context) error {
	now := m.h.now()
	for {
		page, err := m.h.reads.TasksOnOthersLeads(ctx, m.tid, m.plan.From, followerPage)
		if err != nil {
			return fmt.Errorf("tasks member handover: tasks on others' leads: %w", err)
		}
		moved := 0
		for _, held := range page {
			if err := m.h.repo.UpdateByID(ctx, m.tid, held.ID, func(w *workitem.WorkItem) (bool, error) {
				if w.AssignedToMembershipID() != m.plan.From || w.State().IsTerminal() {
					return false, nil
				}
				moved++
				return true, w.ReassignInBatchAs(held.LeadOwner, m.plan.RequestedBy, m.plan.OperatorPersonID, m.plan.Reason, m.plan.ID, now)
			}); err != nil {
				return fmt.Errorf("tasks member handover: move %s: %w", held.ID, mapErr(err))
			}
		}
		if len(page) < followerPage || moved == 0 {
			return nil // the last page, or one that moved nothing (it would be read again): done
		}
	}
}

func (m taskMover) Left(ctx context.Context) (int, error) {
	return m.h.reads.TasksLeftWith(ctx, m.tid, m.plan.From)
}

func isIneligible(err error) bool {
	return errors.Is(err, ErrInvalidAssignee) || errors.Is(err, ErrForbiddenReassign)
}
