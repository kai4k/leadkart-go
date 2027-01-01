package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// ----- AutoCreateChequeFollowUp ---------------------------------------------

// AutoCreateChequeFollowUpCommand is invoked by the Orders cheque subscribers: a bounced cheque with a
// Section 138 reason needs a demand notice within 30 days of the bank's return memo, and a notice
// that was served starts the drawer's 15 days to pay. Creates a follow_up task for the member who
// recorded the step; the customer lead it is about is linked, so the task follows it on reassignment
// (ADR 0076 W7). Idempotent via the source-uniqueness partial index on (entity type, cheque id).
type AutoCreateChequeFollowUpCommand struct {
	TenantID tenancy.ID
	// SourceEntityType names the step ("cheque_demand_notice" or "cheque_payment_window"); with ChequeID
	// it is the idempotency key.
	SourceEntityType string
	ChequeID         string
	LeadID           string
	AssignedTo       string
	Title            string
	Description      string
	DueAt            time.Time
	// ReplaceOnNewDue cancels an open task of the same source whose due date differs (the step was
	// re-recorded with corrected facts, such as the notice's service date) and creates this one. A
	// replay with the same due date is still a no-op.
	ReplaceOnNewDue bool
}

// AutoCreateChequeFollowUpResult lets the subscriber distinguish fresh-create from idempotency-hit.
type AutoCreateChequeFollowUpResult struct {
	WorkItemID     workitem.ID
	AlreadyExisted bool
}

// AutoCreateChequeFollowUpHandler runs the auto-create flow.
type AutoCreateChequeFollowUpHandler struct {
	repo          workitem.Repository
	now           func() time.Time
	newWorkItemID func() workitem.ID
}

// NewAutoCreateChequeFollowUpHandler wires the handler.
func NewAutoCreateChequeFollowUpHandler(repo workitem.Repository, now func() time.Time, newWorkItemID func() workitem.ID) AutoCreateChequeFollowUpHandler {
	if repo == nil {
		panic("command: NewAutoCreateChequeFollowUpHandler repo required")
	}
	if newWorkItemID == nil {
		panic("command: NewAutoCreateChequeFollowUpHandler newWorkItemID required")
	}
	if now == nil {
		panic("command: NewAutoCreateChequeFollowUpHandler now required")
	}
	return AutoCreateChequeFollowUpHandler{repo: repo, now: now, newWorkItemID: newWorkItemID}
}

// Handle persists the follow_up task.
func (h AutoCreateChequeFollowUpHandler) Handle(ctx context.Context, cmd AutoCreateChequeFollowUpCommand) (AutoCreateChequeFollowUpResult, error) {
	switch {
	case cmd.TenantID.IsZero():
		return AutoCreateChequeFollowUpResult{}, errors.New("tasks auto_create_cheque: tenant id required")
	case cmd.SourceEntityType == "" || cmd.ChequeID == "":
		return AutoCreateChequeFollowUpResult{}, errors.New("tasks auto_create_cheque: source pair required")
	case cmd.AssignedTo == "":
		return AutoCreateChequeFollowUpResult{}, errors.New("tasks auto_create_cheque: assignee required")
	case cmd.DueAt.IsZero() || cmd.Title == "":
		return AutoCreateChequeFollowUpResult{}, errors.New("tasks auto_create_cheque: title and due_at required")
	}
	w, err := workitem.NewAutoCreated(workitem.AutoCreateParams{
		ID: h.newWorkItemID(), TenantID: cmd.TenantID, Type: workitem.TypeFollowUp, Priority: workitem.PriorityHigh,
		Title: cmd.Title, Description: cmd.Description,
		AssignedToMembershipID: cmd.AssignedTo, AssignedByMembershipID: cmd.AssignedTo, CreatedByMembershipID: cmd.AssignedTo,
		DueAt: cmd.DueAt, Now: h.now(), LeadID: cmd.LeadID,
		Source: workitem.Source{Module: "orders", EntityType: cmd.SourceEntityType, EntityID: cmd.ChequeID},
	})
	if err != nil {
		return AutoCreateChequeFollowUpResult{}, fmt.Errorf("tasks auto_create_cheque: factory: %w", err)
	}
	if err := h.repo.Add(ctx, w); err != nil {
		if !errors.Is(err, workitem.ErrAlreadyExistsForSource) {
			return AutoCreateChequeFollowUpResult{}, fmt.Errorf("tasks auto_create_cheque: persist: %w", err)
		}
		existing, lookupErr := h.repo.GetOpenBySource(ctx, cmd.TenantID, cmd.SourceEntityType, cmd.ChequeID)
		if errors.Is(lookupErr, workitem.ErrNotFound) {
			return AutoCreateChequeFollowUpResult{AlreadyExisted: true}, nil // the open task closed meanwhile: nothing to do
		}
		if lookupErr != nil {
			return AutoCreateChequeFollowUpResult{}, fmt.Errorf("tasks auto_create_cheque: lookup: %w", lookupErr)
		}
		if !cmd.ReplaceOnNewDue || existing.DueAt().Equal(cmd.DueAt) {
			return AutoCreateChequeFollowUpResult{WorkItemID: existing.ID(), AlreadyExisted: true}, nil
		}
		return h.replace(ctx, cmd, existing.ID(), w)
	}
	return AutoCreateChequeFollowUpResult{WorkItemID: w.ID()}, nil
}

// replace cancels the open task whose deadline the corrected facts moved, then adds the new one.
func (h AutoCreateChequeFollowUpHandler) replace(ctx context.Context, cmd AutoCreateChequeFollowUpCommand, old workitem.ID, w *workitem.WorkItem) (AutoCreateChequeFollowUpResult, error) {
	if err := h.repo.UpdateByID(ctx, cmd.TenantID, old, func(wi *workitem.WorkItem) (bool, error) {
		return true, wi.Cancel(cmd.AssignedTo, "the deadline changed: replaced by a new task", h.now())
	}); err != nil {
		return AutoCreateChequeFollowUpResult{}, fmt.Errorf("tasks auto_create_cheque: cancel the task with the old deadline: %w", err)
	}
	if err := h.repo.Add(ctx, w); err != nil {
		return AutoCreateChequeFollowUpResult{}, fmt.Errorf("tasks auto_create_cheque: persist the new deadline: %w", err)
	}
	return AutoCreateChequeFollowUpResult{WorkItemID: w.ID()}, nil
}
