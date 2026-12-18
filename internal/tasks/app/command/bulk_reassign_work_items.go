package command

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/bulktransfer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// Skip codes of a bulk reassignment: a task the call did not move, and why. A task the caller may
// not see is indistinguishable from one that does not exist (ADR 0076 V10).
const (
	SkipCodeWorkItemNotFound = "work_item_not_found"
	SkipCodeWorkItemTerminal = "work_item_terminal"
	// SkipCodeWorkItemMoved marks a task that left the source member between the selection and its
	// turn (mode 2): someone else's reassignment wins, the bulk call does not pull it back.
	SkipCodeWorkItemMoved = "work_item_moved"
)

// errTaskMoved is the closure's signal for [SkipCodeWorkItemMoved].
var errTaskMoved = errors.New("tasks bulk reassign: the task left the source member")

// BulkReassignWorkItemsCommand moves tasks to one member: the listed tasks, or every open task the
// source member holds (ADR 0076 L6; the CRM bulk transfer's twin, sharing common/bulktransfer).
type BulkReassignWorkItemsCommand struct {
	TenantID   tenant.ID
	ToAssignee string
	ActedBy    string
	// ActOperatorID is the platform person behind a call made by platform staff, who has no member of
	// this company to stamp: set instead of ActedBy (ADR 0077).
	ActOperatorID string
	Reason        string

	WorkItemIDs  []workitem.ID // mode 1: these tasks
	FromAssignee string        // mode 2: every open task this member holds

	// BatchID, when set, is the id the moved tasks' history and events share, instead of a fresh one
	// (a leaver's handover id).
	BatchID string

	// WithoutLead (mode 2) leaves out the tasks that belong to a CRM lead: they follow the lead.
	WithoutLead bool

	// Limit caps the tasks moved by this call: 0 or above bulktransfer.Max means bulktransfer.Max.
	Limit int
	// OnlyVisibleTo is the caller's scope as for a single reassignment (nil = the company); a task
	// outside it is skipped as [SkipCodeWorkItemNotFound].
	OnlyVisibleTo *Visibility
	// MayAssignTo is the caller's scope as a target rule (W5, the resolved scope's MayAssignTo): nil
	// means any current member, active or switched off (the caller's scope is the company).
	MayAssignTo func(member string) bool
}

// BulkSkip is a task the call did not move and why: the one skip shape of every bulk transfer.
type BulkSkip = bulktransfer.Skip[workitem.ID]

// BulkReassignWorkItemsResult is the answer of one call, the one result shape of every bulk
// transfer. Assigned counts the tasks now with the target, including ones it already held.
type BulkReassignWorkItemsResult = bulktransfer.Result[workitem.ID]

// BulkReassignWorkItemsHandler runs the bulk transfer. Each task is its own transaction (the
// repository owns it), so a call interrupted half way has moved some tasks and no more: the event
// of each carries the batch id, and the call is safe to repeat. Unlike CRM, which moves every lead
// in one all-or-nothing transaction (a lead's move, its history row and its reminders are one
// unit), a task is one aggregate with no cross-row invariant, so one slow or stuck task never
// holds 500 row locks and a retry reports the same count (see [bulktransfer.Result]).
type BulkReassignWorkItemsHandler struct {
	reassign   ReassignWorkItemHandler
	repo       workitem.Repository
	newBatchID func() string
}

// NewBulkReassignWorkItemsHandler wires the handler on the single reassignment's target rules.
// newBatchID mints the id the moved tasks' events share.
func NewBulkReassignWorkItemsHandler(reassign ReassignWorkItemHandler, repo workitem.Repository, newBatchID func() string) BulkReassignWorkItemsHandler {
	if repo == nil {
		panic("command: NewBulkReassignWorkItemsHandler repo required")
	}
	if newBatchID == nil {
		panic("command: NewBulkReassignWorkItemsHandler newBatchID required")
	}
	return BulkReassignWorkItemsHandler{reassign: reassign, repo: repo, newBatchID: newBatchID}
}

// Handle moves the tasks. An unknown, left or out-of-scope target is [ErrInvalidAssignee] /
// [ErrForbiddenReassign] for the whole call, answered before anything moves.
func (h BulkReassignWorkItemsHandler) Handle(ctx context.Context, cmd BulkReassignWorkItemsCommand) (BulkReassignWorkItemsResult, error) {
	if cmd.TenantID.IsZero() || cmd.ToAssignee == "" || (cmd.ActedBy == "" && cmd.ActOperatorID == "") {
		return BulkReassignWorkItemsResult{}, errors.New("tasks bulk reassign: tenant, target and actor required")
	}
	if err := bulktransfer.CheckSelection(len(cmd.WorkItemIDs), cmd.FromAssignee); err != nil {
		return BulkReassignWorkItemsResult{}, err
	}
	if err := checkAssignee(ctx, h.reassign.memberships, cmd.TenantID, cmd.ToAssignee, cmd.MayAssignTo); err != nil {
		return BulkReassignWorkItemsResult{}, err
	}
	ids, remaining, err := h.selectWorkItems(ctx, cmd)
	if err != nil {
		return BulkReassignWorkItemsResult{}, err
	}
	out := BulkReassignWorkItemsResult{BatchID: cmp.Or(cmd.BatchID, h.newBatchID()), Remaining: remaining}
	now := h.reassign.now()
	for _, id := range ids {
		err := h.repo.UpdateByID(ctx, cmd.TenantID, id, func(w *workitem.WorkItem) (bool, error) {
			if err := cmd.OnlyVisibleTo.guard(w); err != nil {
				return false, err
			}
			old := w.AssignedToMembershipID()
			if cmd.FromAssignee != "" && old != cmd.FromAssignee {
				// mode 2 moves what the source member still holds: a task someone moved since the
				// selection keeps that decision (LVR-I10, the CRM twin's lead_moved)
				return false, errTaskMoved
			}
			if err := w.ReassignInBatchAs(cmd.ToAssignee, cmd.ActedBy, cmd.ActOperatorID, cmd.Reason, out.BatchID, now); err != nil {
				return false, err
			}
			return w.AssignedToMembershipID() != old, nil // already with the target: nothing to write
		})
		switch {
		case err == nil:
			out.Assigned++ // moved now, or already held by the target: the same answer on a repeat
		case errors.Is(err, workitem.ErrNotFound):
			out.Skipped = append(out.Skipped, BulkSkip{ID: id, Code: SkipCodeWorkItemNotFound})
		case errors.Is(err, workitem.ErrConflict):
			out.Skipped = append(out.Skipped, BulkSkip{ID: id, Code: SkipCodeWorkItemTerminal})
		case errors.Is(err, errTaskMoved):
			out.Skipped = append(out.Skipped, BulkSkip{ID: id, Code: SkipCodeWorkItemMoved})
		default:
			return BulkReassignWorkItemsResult{}, fmt.Errorf("tasks bulk reassign: move %s: %w", id, err)
		}
	}
	return out, nil
}

// selectWorkItems picks the tasks of this call (see [bulktransfer.Pick]).
func (h BulkReassignWorkItemsHandler) selectWorkItems(ctx context.Context, cmd BulkReassignWorkItemsCommand) ([]workitem.ID, int, error) {
	filter := workitem.ListFilter{AssignedToMembershipID: cmd.FromAssignee, OpenOnly: true, WithoutLead: cmd.WithoutLead}
	if v := cmd.OnlyVisibleTo; v != nil {
		filter.SelfFilter = v.Members
		if filter.SelfFilter == nil {
			filter.SelfFilter = []string{} // restricted to nobody, never "the whole company"
		}
		filter.AlsoAssignedBy = v.AssignedBy
	}
	return bulktransfer.Pick(cmd.WorkItemIDs, cmd.Limit, pagination.BindTenant(pagination.ListTasksWorkItems, cmd.TenantID),
		func(cursor pagination.Cursor) (pagination.Page[*workitem.WorkItem], error) {
			return h.repo.ListPage(ctx, cmd.TenantID, filter, cursor, pagination.MaxPageSize)
		},
		func(w *workitem.WorkItem) (workitem.ID, bool) { return w.ID(), true })
}
