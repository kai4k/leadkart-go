package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/leadkart/leadkart-go/internal/tasks/integrationevents"
)

// How a handover chose its receiver (ADR 0077); the strings are the wire values of the result.
const (
	HandoverChosenManager  = "manager"
	HandoverChosenMember   = "member"
	HandoverChosenAuto     = "auto"
	HandoverChosenFallback = "fallback"
)

// OutboxEnqueuer writes integration events no aggregate carries, in the active unit of work.
type OutboxEnqueuer interface {
	EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error
}

// MemberHandoverCommand moves every open task a deactivated member holds, as the plan their
// deactivation carried (ADR 0077). Fields as in the CRM twin; Candidates hold tasks.work_items.manage.
type MemberHandoverCommand struct {
	TenantID    tenant.ID
	HandoverID  uuid.UUID
	FromMember  string
	To          string
	Target      string
	Candidates  []string
	RequestedBy string // the admin who deactivated; empty when platform staff did
	// OperatorPersonID is the platform person who deactivated, set when RequestedBy is empty: the moves
	// are stamped with it, never with the leaver (ADR 0077).
	OperatorPersonID string
	Reason           string
	At               time.Time
}

// MemberHandoverHandler hands a leaver's open tasks over and reports the result on the outbox.
// Tasks that belong to a lead are not its business: they follow the lead. It is replay-safe: a bulk
// call moves only the open tasks the leaver still holds.
type MemberHandoverHandler struct {
	bulk     BulkReassignWorkItemsHandler
	repo     workitem.Repository
	uow      pg.UnitOfWork
	enqueuer OutboxEnqueuer
}

// NewMemberHandoverHandler wires the handler.
func NewMemberHandoverHandler(bulk BulkReassignWorkItemsHandler, repo workitem.Repository, uow pg.UnitOfWork, enqueuer OutboxEnqueuer) MemberHandoverHandler {
	if repo == nil || uow == nil || enqueuer == nil {
		panic("command: NewMemberHandoverHandler repo, uow and enqueuer required")
	}
	return MemberHandoverHandler{bulk: bulk, repo: repo, uow: uow, enqueuer: enqueuer}
}

// Handle picks the receiver (the named one; for auto the teammate with the fewest open tasks, ties
// to the lowest id), moves every open task, and records the outcome. A receiver that cannot take
// the work falls back to the plan's target, then to leaving the tasks where they are.
func (h MemberHandoverHandler) Handle(ctx context.Context, cmd MemberHandoverCommand) error {
	if cmd.TenantID.IsZero() || cmd.FromMember == "" || cmd.HandoverID == uuid.Nil {
		return errors.New("tasks member handover: tenant, handover and member required")
	}
	chosen, receiver := cmd.To, cmd.Target
	if cmd.To == HandoverChosenAuto {
		picked, err := h.lightest(ctx, cmd.TenantID, cmd.Candidates, cmd.FromMember)
		if err != nil {
			return err
		}
		if picked == "" {
			chosen = HandoverChosenManager
		} else {
			receiver = picked
		}
	}
	assigned, err := 0, ErrInvalidAssignee // nobody may take the work: it stays where it is
	if receiver != "" {
		assigned, err = h.moveAll(ctx, cmd, receiver)
	}
	if isIneligible(err) && receiver != cmd.Target && cmd.Target != "" {
		chosen, receiver = HandoverChosenManager, cmd.Target
		assigned, err = h.moveAll(ctx, cmd, receiver)
	}
	if isIneligible(err) {
		chosen, receiver, assigned, err = HandoverChosenFallback, "", 0, nil
	}
	if err != nil {
		return err
	}
	left, err := h.unlinked(ctx, cmd.TenantID, cmd.FromMember)
	if err != nil {
		return err
	}
	ev := integrationevents.WorkItemsHandedOverV1{
		HandoverID: cmd.HandoverID, Chosen: chosen, Assigned: assigned, Remaining: left, OccurredAtUTC: cmd.At.UTC(),
	}
	for _, f := range []struct {
		raw string
		dst *uuid.UUID
	}{{cmd.TenantID.String(), &ev.TenantIDClaim}, {cmd.FromMember, &ev.FromMembershipID}, {receiver, &ev.TargetMembershipID}} {
		if f.raw == "" {
			continue
		}
		id, perr := uuid.Parse(f.raw)
		if perr != nil {
			return fmt.Errorf("tasks member handover: parse id %q: %w", f.raw, perr)
		}
		*f.dst = id
	}
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.enqueuer.EnqueueInTx(ctx, ev)
	})
}

func isIneligible(err error) bool {
	return errors.Is(err, ErrInvalidAssignee) || errors.Is(err, ErrForbiddenReassign)
}

func (h MemberHandoverHandler) moveAll(ctx context.Context, cmd MemberHandoverCommand, receiver string) (int, error) {
	if cmd.RequestedBy == "" && cmd.OperatorPersonID == "" {
		return 0, errors.New("tasks member handover: the deactivating member or operator is required")
	}
	total := 0
	for {
		res, err := h.bulk.Handle(ctx, BulkReassignWorkItemsCommand{
			TenantID: cmd.TenantID, ToAssignee: receiver, ActedBy: cmd.RequestedBy, ActOperatorID: cmd.OperatorPersonID, Reason: cmd.Reason, FromAssignee: cmd.FromMember,
			BatchID: cmd.HandoverID.String(), WithoutLead: true, // a lead's tasks follow the lead (crm.lead_assigned.v1): one owner moves them, never two
		})
		if err != nil {
			return total, err
		}
		total += res.Assigned
		if res.Remaining == 0 || res.Assigned == 0 {
			return total, nil
		}
	}
}

func (h MemberHandoverHandler) lightest(ctx context.Context, tid tenant.ID, candidates []string, leaver string) (string, error) {
	best, bestLoad, bestLast := "", 0, time.Time{}
	for _, c := range slices.Sorted(slices.Values(candidates)) { // sorted: a redelivery chooses the same member
		if c == leaver {
			continue
		}
		counts, err := h.repo.CountOpenByState(ctx, tid, c)
		if err != nil {
			return "", fmt.Errorf("tasks member handover: open tasks of %s: %w", c, err)
		}
		load := counts.Pending + counts.InProgress + counts.Overdue
		// fewest open tasks; on a tie, the member who was last given one longest ago (never = longest)
		if best == "" || load < bestLoad || (load == bestLoad && counts.LastAssignedAt.Before(bestLast)) {
			best, bestLoad, bestLast = c, load, counts.LastAssignedAt
		}
	}
	return best, nil
}

// unlinked counts the open tasks the member still holds that belong to no lead (what this job is
// answerable for; a lead's tasks are the lead event's), up to one page.
func (h MemberHandoverHandler) unlinked(ctx context.Context, tid tenant.ID, member string) (int, error) {
	page, err := h.repo.ListPage(ctx, tid, workitem.ListFilter{AssignedToMembershipID: member, OpenOnly: true, WithoutLead: true}, pagination.Cursor{}, pagination.MaxPageSize)
	if err != nil {
		return 0, fmt.Errorf("tasks member handover: open tasks of %s: %w", member, err)
	}
	return len(page.Items), nil
}

func (h MemberHandoverHandler) open(ctx context.Context, tid tenant.ID, member string) (int, error) {
	c, err := h.repo.CountOpenByState(ctx, tid, member)
	if err != nil {
		return 0, fmt.Errorf("tasks member handover: open tasks of %s: %w", member, err)
	}
	return c.Pending + c.InProgress + c.Overdue, nil
}
