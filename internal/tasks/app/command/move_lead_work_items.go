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
	Reason   string
}

// MoveLeadWorkItemsResult is how many tasks moved.
type MoveLeadWorkItemsResult struct {
	Moved int
}

// MoveLeadWorkItemsHandler moves a reassigned lead's open tasks. It is a system flow driven by the
// crm.lead_assigned.v1 event, so it runs with no caller scope: the CRM decided who may hold the
// lead. Only tasks still held by the previous assignee move, so a replay or a hand-edited task is
// never overwritten, and a finished task is history and stays.
type MoveLeadWorkItemsHandler struct {
	repo workitem.Repository
	now  func() time.Time
}

// NewMoveLeadWorkItemsHandler wires the handler.
func NewMoveLeadWorkItemsHandler(repo workitem.Repository, now func() time.Time) MoveLeadWorkItemsHandler {
	if repo == nil {
		panic("command: NewMoveLeadWorkItemsHandler repo required")
	}
	if now == nil {
		now = time.Now
	}
	return MoveLeadWorkItemsHandler{repo: repo, now: now}
}

// Handle moves the tasks, one transaction per task.
func (h MoveLeadWorkItemsHandler) Handle(ctx context.Context, cmd MoveLeadWorkItemsCommand) (MoveLeadWorkItemsResult, error) {
	if cmd.TenantID.IsZero() || cmd.LeadID == "" || cmd.To == "" || cmd.By == "" {
		return MoveLeadWorkItemsResult{}, errors.New("tasks move lead work items: tenant, lead, target and actor required")
	}
	if cmd.From == "" {
		return MoveLeadWorkItemsResult{}, nil
	}
	filter := workitem.ListFilter{LeadID: cmd.LeadID, AssignedToMembershipID: cmd.From, OpenOnly: true}
	now := h.now()
	var out MoveLeadWorkItemsResult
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
				moved, err = reassign(w, cmd.To, cmd.By, cmd.Reason, now)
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
		next, err := pagination.Decode(page.NextCursor)
		if err != nil {
			return out, fmt.Errorf("tasks move lead work items: next page: %w", err)
		}
		cursor = next
	}
}
