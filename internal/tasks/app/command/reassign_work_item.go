package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// ReassignWorkItemCommand carries a reassign-task request.
type ReassignWorkItemCommand struct {
	TenantID                 tenant.ID
	WorkItemID               workitem.ID
	NewAssigneeMembershipID  string
	ReassignedByMembershipID string
	Reason                   string
	// MayAssignTo is the actor's scope as a target rule (ADR 0076 W5, the resolved scope's
	// MayAssignTo): the target must be a CURRENT member (active or switched off, not one who has
	// left, ADR 0079) the rule accepts. nil means the actor's scope is the whole company: any current member.
	MayAssignTo func(member string) bool
	// OnlyVisibleTo is the caller's scope, checked inside the transaction (ADR 0076 W8) before
	// the target is looked at; nil = unrestricted.
	OnlyVisibleTo *Visibility
}

// ReassignWorkItemHandler runs the scope-gated reassignment flow.
// Per BRD §6.7 and ADR 0076 W5: the actor may only move a task to an
// CURRENT member (not one who has left) the actor's resolved scope allows ([ReassignWorkItemCommand.MayAssignTo]:
// themselves, their subtree, or anyone for a whole-company scope). The caller's port resolves
// the scope once; the handler does no second tree walk.
type ReassignWorkItemHandler struct {
	repo        workitem.Repository
	memberships MembershipReader
	now         func() time.Time
}

// NewReassignWorkItemHandler wires the handler.
func NewReassignWorkItemHandler(
	repo workitem.Repository,
	memberships MembershipReader,
	now func() time.Time,
) ReassignWorkItemHandler {
	if repo == nil {
		panic("command: NewReassignWorkItemHandler repo required")
	}
	if memberships == nil {
		panic("command: NewReassignWorkItemHandler memberships required")
	}
	if now == nil {
		panic("command: NewReassignWorkItemHandler now required")
	}
	return ReassignWorkItemHandler{repo: repo, memberships: memberships, now: now}
}

// Handle reassigns the task. Order of answers (ADR 0076 W2): a task outside the caller's scope is
// [ErrWorkItemNotFound]; then a target that is unknown, left or outside the actor's scope is
// [ErrInvalidAssignee] / [ErrForbiddenReassign]. The scope is checked inside the update
// transaction on the locked row; the target is decided before it opens.
func (h ReassignWorkItemHandler) Handle(ctx context.Context, cmd ReassignWorkItemCommand) error {
	if err := validateReassign(cmd); err != nil {
		return err
	}
	now := h.now()
	// The target does not depend on the row, so it is decided BEFORE the update transaction opens:
	// no membership probe or tree walk takes another pool connection while the work item's is held
	// (the trap ADR 0072 named, kept by ADR 0086, Decision 9). The verdict is returned inside the closure only after the scope guard, which keeps
	// the answer order (404, then the target).
	targetErr := h.checkTarget(ctx, cmd)
	err := h.repo.UpdateByID(ctx, cmd.TenantID, cmd.WorkItemID, func(w *workitem.WorkItem) (bool, error) {
		if err := cmd.OnlyVisibleTo.guard(w); err != nil {
			return false, err
		}
		if targetErr != nil {
			return false, targetErr
		}
		return reassign(w, cmd.NewAssigneeMembershipID, cmd.ReassignedByMembershipID, "", cmd.Reason, now)
	})
	return mapErr(err)
}

func validateReassign(cmd ReassignWorkItemCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("tasks reassign: tenant id required")
	}
	if cmd.WorkItemID.IsZero() {
		return errors.New("tasks reassign: work item id required")
	}
	if cmd.NewAssigneeMembershipID == "" {
		return errors.New("tasks reassign: new assignee membership id required")
	}
	if cmd.ReassignedByMembershipID == "" {
		return errors.New("tasks reassign: reassigned-by membership id required")
	}
	return nil
}

// checkTarget is ADR 0076 W5 for one target: a current member the actor's scope allows.
func (h ReassignWorkItemHandler) checkTarget(ctx context.Context, cmd ReassignWorkItemCommand) error {
	return checkAssignee(ctx, h.memberships, cmd.TenantID, cmd.NewAssigneeMembershipID, cmd.MayAssignTo)
}

// checkAssignee answers whether the actor may hand work to target: target must be a current member of the
// tenant (active or switched off) (ErrInvalidAssignee) and the actor's scope rule must accept it (ErrForbiddenReassign; a
// nil rule is the whole company). Shared by the single and the bulk reassignment.
func checkAssignee(ctx context.Context, memberships MembershipReader, tenantID tenant.ID, target string, mayAssignTo func(string) bool) error {
	exists, err := memberships.ExistsCurrentInTenant(ctx, tenantID, target)
	if err != nil {
		return fmt.Errorf("tasks reassign: membership probe: %w", err)
	}
	if !exists {
		return ErrInvalidAssignee
	}
	if mayAssignTo != nil && !mayAssignTo(target) {
		return ErrForbiddenReassign
	}
	return nil
}

// reassign moves one work item inside an update closure; it reports whether anything changed.
func reassign(w *workitem.WorkItem, to, by, actOperatorID, reason string, now time.Time) (bool, error) {
	old := w.AssignedToMembershipID()
	if err := w.ReassignInBatchAs(to, by, actOperatorID, reason, "", now); err != nil {
		return false, err
	}
	return w.AssignedToMembershipID() != old, nil // unchanged = idempotent
}
