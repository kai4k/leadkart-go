package command

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// SubmitWorkItemCommand sends the actor's own task to its reviewer.
type SubmitWorkItemCommand struct {
	TenantID   tenancy.ID
	WorkItemID workitem.ID
	ActorID    string
	Note       string
	// OnlyVisibleTo is the caller's scope, checked inside the transaction (ADR 0076 W8); nil = unrestricted.
	OnlyVisibleTo *Visibility
}

// SubmitWorkItemHandler runs the submit flow.
type SubmitWorkItemHandler struct {
	repo workitem.Repository
	now  func() time.Time
}

// NewSubmitWorkItemHandler wires the handler.
func NewSubmitWorkItemHandler(repo workitem.Repository, now func() time.Time) SubmitWorkItemHandler {
	if repo == nil || now == nil {
		panic("command: NewSubmitWorkItemHandler repo and now required")
	}
	return SubmitWorkItemHandler{repo: repo, now: now}
}

// Handle moves the task to in_review; a task already there stays as it is.
func (h SubmitWorkItemHandler) Handle(ctx context.Context, cmd SubmitWorkItemCommand) error {
	now := h.now()
	return mapErr(h.repo.UpdateByID(ctx, cmd.TenantID, cmd.WorkItemID, func(w *workitem.WorkItem) (bool, error) {
		if err := cmd.OnlyVisibleTo.guard(w); err != nil {
			return false, err
		}
		old := w.State()
		if err := w.Submit(cmd.ActorID, cmd.Note, now); err != nil {
			return false, err
		}
		return w.State() != old, nil
	}))
}

// ReviewDecisionCommand approves or returns work in review.
type ReviewDecisionCommand struct {
	TenantID   tenancy.ID
	WorkItemID workitem.ID
	ActorID    string
	Comment    string
	// OnlyVisibleTo is the caller's scope; the task's reviewer passes it whatever it says.
	OnlyVisibleTo *Visibility
	// MayDecideFor is the caller's reassign reach over the assignee; nil = none.
	MayDecideFor func(assignee string) bool
}

// authorise answers who may decide: the reviewer, or somebody who sees the task and may reassign it
// away from the assignee. The assignee passes through to the aggregate's self_decision refusal.
func (c ReviewDecisionCommand) authorise(w *workitem.WorkItem) error {
	if c.ActorID == w.ReviewerID() {
		return nil
	}
	if err := c.OnlyVisibleTo.guard(w); err != nil {
		return err
	}
	if c.ActorID == w.AssignedToMembershipID() || (c.MayDecideFor != nil && c.MayDecideFor(w.AssignedToMembershipID())) {
		return nil
	}
	return workitem.ErrNotReviewer
}

// ApproveWorkItemHandler completes work in review.
type ApproveWorkItemHandler struct {
	repo workitem.Repository
	now  func() time.Time
}

// NewApproveWorkItemHandler wires the handler.
func NewApproveWorkItemHandler(repo workitem.Repository, now func() time.Time) ApproveWorkItemHandler {
	if repo == nil || now == nil {
		panic("command: NewApproveWorkItemHandler repo and now required")
	}
	return ApproveWorkItemHandler{repo: repo, now: now}
}

// Handle completes the task, crediting the assignee.
func (h ApproveWorkItemHandler) Handle(ctx context.Context, cmd ReviewDecisionCommand) error {
	now := h.now()
	return mapErr(h.repo.UpdateByID(ctx, cmd.TenantID, cmd.WorkItemID, func(w *workitem.WorkItem) (bool, error) {
		if err := cmd.authorise(w); err != nil {
			return false, err
		}
		if err := w.Approve(cmd.ActorID, cmd.Comment, now); err != nil {
			return false, err
		}
		return true, nil
	}))
}

// ReturnWorkItemHandler sends work in review back to the assignee.
type ReturnWorkItemHandler struct {
	repo workitem.Repository
	now  func() time.Time
}

// NewReturnWorkItemHandler wires the handler.
func NewReturnWorkItemHandler(repo workitem.Repository, now func() time.Time) ReturnWorkItemHandler {
	if repo == nil || now == nil {
		panic("command: NewReturnWorkItemHandler repo and now required")
	}
	return ReturnWorkItemHandler{repo: repo, now: now}
}

// Handle returns the task to in_progress with the reviewer's comment.
func (h ReturnWorkItemHandler) Handle(ctx context.Context, cmd ReviewDecisionCommand) error {
	now := h.now()
	return mapErr(h.repo.UpdateByID(ctx, cmd.TenantID, cmd.WorkItemID, func(w *workitem.WorkItem) (bool, error) {
		if err := cmd.authorise(w); err != nil {
			return false, err
		}
		if err := w.Return(cmd.ActorID, cmd.Comment, now); err != nil {
			return false, err
		}
		return true, nil
	}))
}

// MarkRemindedCommand carries one due-soon reminder from the periodic DueSoonScan job.
type MarkRemindedCommand struct {
	TenantID   tenancy.ID
	WorkItemID workitem.ID
}

// MarkRemindedHandler records the reminder.
type MarkRemindedHandler struct {
	repo workitem.Repository
	now  func() time.Time
}

// NewMarkRemindedHandler wires the handler.
func NewMarkRemindedHandler(repo workitem.Repository, now func() time.Time) MarkRemindedHandler {
	if repo == nil || now == nil {
		panic("command: NewMarkRemindedHandler repo and now required")
	}
	return MarkRemindedHandler{repo: repo, now: now}
}

// Handle reminds once; a task no longer due a reminder is left alone.
func (h MarkRemindedHandler) Handle(ctx context.Context, cmd MarkRemindedCommand) error {
	now := h.now()
	return mapErr(h.repo.UpdateByID(ctx, cmd.TenantID, cmd.WorkItemID, func(w *workitem.WorkItem) (bool, error) {
		was := w.RemindedAt()
		if err := w.MarkReminded(now); err != nil {
			return false, err
		}
		return !w.RemindedAt().Equal(was), nil
	}))
}
