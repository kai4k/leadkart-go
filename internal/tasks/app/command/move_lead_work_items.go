package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// MoveLeadWorkItemsCommand carries a lead's reassignment to Tasks (ADR 0076 W7): the open tasks
// raised for LeadID that From holds now belong to To. By and Reason are the lead reassignment's
// own actor and reason, so each moved task's own reassignment event reads as the same act.
type MoveLeadWorkItemsCommand struct {
	TenantID tenant.ID
	LeadID   string
	From     string // the lead's previous assignee; empty on a first assignment, which moves nothing
	To       string
	By       string
	// ActOperatorID is the platform person behind a lead move made by platform staff, set instead of
	// By (ADR 0077): each moved task is stamped with the operator, not with a member.
	ActOperatorID string
	Reason        string
	// Version is the lead's assignment version (CRM's fencing token carried on the event); the
	// watermark orders a lead's assignments by it, never by a clock.
	Version int64
}

// MoveLeadWorkItemsResult is how many tasks moved, and whether the event was stale (an
// assignment older than one already applied, so the tasks went to the lead's current holder).
type MoveLeadWorkItemsResult struct {
	Moved int
	Stale bool
}

// MoveLeadWorkItemsHandler moves a reassigned lead's open tasks. It is a system flow driven by the
// crm.lead_assigned.v1 event, so it runs with no caller scope: the CRM decided who may hold the
// lead. Only tasks still held by the previous assignee move, so a replay or a hand-edited task is
// never overwritten, and a finished task is history and stays.
//
// Events can be applied out of order (a dead-letter replay), so the move is gated by a per-lead
// watermark ([workitem.LeadOwnerTracker]): a stale event (older than one already applied) never moves
// a task backwards. It moves the previous holder's tasks to the lead's CURRENT holder by the
// watermark, which for an in-order event is the event's own target.
type MoveLeadWorkItemsHandler struct {
	repo  workitem.Repository
	owner workitem.LeadOwnerTracker
	now   func() time.Time
}

// NewMoveLeadWorkItemsHandler wires the handler.
func NewMoveLeadWorkItemsHandler(repo workitem.Repository, owner workitem.LeadOwnerTracker, now func() time.Time) MoveLeadWorkItemsHandler {
	if repo == nil {
		panic("command: NewMoveLeadWorkItemsHandler repo required")
	}
	if owner == nil {
		panic("command: NewMoveLeadWorkItemsHandler lead ownership required")
	}
	if now == nil {
		panic("command: NewMoveLeadWorkItemsHandler now required")
	}
	return MoveLeadWorkItemsHandler{repo: repo, owner: owner, now: now}
}

// Handle moves the tasks, one transaction per task.
func (h MoveLeadWorkItemsHandler) Handle(ctx context.Context, cmd MoveLeadWorkItemsCommand) (MoveLeadWorkItemsResult, error) {
	if cmd.TenantID.IsZero() || cmd.LeadID == "" || cmd.To == "" || (cmd.By == "" && cmd.ActOperatorID == "") {
		return MoveLeadWorkItemsResult{}, errors.New("tasks move lead work items: tenant, lead, target and actor required")
	}
	now := h.now()
	// the watermark sees every event, a first assignment included: it is the lead's owner of record
	current, err := h.owner.Advance(ctx, cmd.TenantID, cmd.LeadID, cmd.To, cmd.Version)
	if err != nil {
		return MoveLeadWorkItemsResult{}, fmt.Errorf("tasks move lead work items: lead watermark: %w", err)
	}
	stale := current != cmd.To
	if cmd.From == "" {
		return MoveLeadWorkItemsResult{Stale: stale}, nil
	}
	cmd.To = current // a stale event moves tasks to who holds the lead now, never to its own target
	if cmd.From == cmd.To {
		return MoveLeadWorkItemsResult{Stale: stale}, nil
	}
	filter := workitem.ListFilter{LeadID: cmd.LeadID, AssignedToMembershipID: cmd.From, OpenOnly: true}
	out := MoveLeadWorkItemsResult{Stale: stale}
	var cursor pagination.Cursor
	for {
		page, err := h.repo.ListPage(ctx, cmd.TenantID, filter, cursor, pagination.MaxPageSize)
		if err != nil {
			return out, fmt.Errorf("tasks move lead work items: list: %w", err)
		}
		for _, w := range page.Items {
			moved := false
			err := h.repo.UpdateByID(ctx, cmd.TenantID, w.ID(), func(w *workitem.WorkItem) (bool, error) {
				if w.AssignedToMembershipID() != cmd.From || w.State().IsTerminal() {
					return false, nil // changed hands or finished since the list
				}
				var err error
				moved, err = reassign(w, cmd.To, cmd.By, cmd.ActOperatorID, cmd.Reason, now)
				return moved, err
			})
			if err != nil {
				return out, fmt.Errorf("tasks move lead work items: move %s: %w", w.ID(), mapErr(err))
			}
			if moved {
				out.Moved++
			}
		}
		if !page.HasMore {
			return out, nil
		}
		next, err := pagination.Decode(page.NextCursor, pagination.BindTenant(pagination.ListTasksWorkItems, cmd.TenantID))
		if err != nil {
			return out, fmt.Errorf("tasks move lead work items: next page: %w", err)
		}
		cursor = next
	}
}
