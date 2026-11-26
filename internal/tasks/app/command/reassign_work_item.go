package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	// AnyActiveMember is set for an actor whose scope is the whole company (ADR 0076 W5): the
	// target may be any ACTIVE member, not only someone in the actor's subtree.
	AnyActiveMember bool
	// OnlyVisibleTo is the caller's scope, checked inside the transaction (ADR 0076 W8) before
	// the target is looked at; nil = unrestricted.
	OnlyVisibleTo *Visibility
}

// ReassignWorkItemHandler runs the hierarchy-gated reassignment flow.
// Per BRD §6.7: the actor (reassigner) may only move a task to a
// membership in their subordinate scope (or themselves). Platform
// callers / SuperUsers short-circuit the check at the HTTP-layer
// (handler decides whether to pass an open SubordinateSet or rely on
// the gate here).
type ReassignWorkItemHandler struct {
	repo        workitem.Repository
	hierarchy   HierarchyReader
	memberships MembershipReader
	now         func() time.Time
}

// NewReassignWorkItemHandler wires the handler.
func NewReassignWorkItemHandler(
	repo workitem.Repository,
	hierarchy HierarchyReader,
	memberships MembershipReader,
	now func() time.Time,
) ReassignWorkItemHandler {
	if repo == nil {
		panic("command: NewReassignWorkItemHandler repo required")
	}
	if hierarchy == nil {
		panic("command: NewReassignWorkItemHandler hierarchy required")
	}
	if memberships == nil {
		panic("command: NewReassignWorkItemHandler memberships required")
	}
	if now == nil {
		now = time.Now
	}
	return ReassignWorkItemHandler{repo: repo, hierarchy: hierarchy, memberships: memberships, now: now}
}

// Handle reassigns the task. Order of answers (ADR 0076 W2): a task outside the caller's scope is
// [ErrWorkItemNotFound]; then a target that is unknown, inactive or outside the actor's scope is
// [ErrInvalidAssignee] / [ErrForbiddenReassign]. The scope is checked inside the update
// transaction on the locked row; the target is decided before it opens.
func (h ReassignWorkItemHandler) Handle(ctx context.Context, cmd ReassignWorkItemCommand) error {
	if err := validateReassign(cmd); err != nil {
		return err
	}
	now := h.now()
	// The target does not depend on the row, so it is decided BEFORE the update transaction opens:
	// no membership probe or tree walk takes another pool connection while the work item's is held
	// (ADR 0072). The verdict is returned inside the closure only after the scope guard, which keeps
	// the answer order (404, then the target).
	targetErr := h.checkTarget(ctx, cmd)
	err := h.repo.UpdateByID(ctx, cmd.TenantID, cmd.WorkItemID, func(w *workitem.WorkItem) (bool, error) {
		if err := cmd.OnlyVisibleTo.guard(w); err != nil {
			return false, err
		}
		if targetErr != nil {
			return false, targetErr
		}
		return reassign(w, cmd.NewAssigneeMembershipID, cmd.ReassignedByMembershipID, cmd.Reason, now)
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

// checkTarget is ADR 0076 W5 for one target: an active member, and, unless the actor's scope is the
// company, inside the actor's subordinate set (self included).
func (h ReassignWorkItemHandler) checkTarget(ctx context.Context, cmd ReassignWorkItemCommand) error {
	return checkAssignee(ctx, h.memberships, h.hierarchy, cmd.TenantID, cmd.NewAssigneeMembershipID, cmd.ReassignedByMembershipID, cmd.AnyActiveMember)
}

// checkAssignee answers whether actor may hand work to target: target must be active in the
// tenant (ErrInvalidAssignee) and, unless anyActive, inside actor's subordinate set
// (ErrForbiddenReassign). Shared by the single and the bulk reassignment.
func checkAssignee(ctx context.Context, memberships MembershipReader, hierarchy HierarchyReader, tenantID tenant.ID, target, actor string, anyActive bool) error {
	exists, err := memberships.ExistsActiveInTenant(ctx, tenantID, target)
	if err != nil {
		return fmt.Errorf("tasks reassign: membership probe: %w", err)
	}
	if !exists {
		return ErrInvalidAssignee
	}
	if anyActive {
		return nil
	}
	visible, err := hierarchy.ListSubordinateMembershipIDs(ctx, tenantID, actor)
	if err != nil {
		return fmt.Errorf("tasks reassign: hierarchy lookup: %w", err)
	}
	if !slices.Contains(visible, target) {
		return ErrForbiddenReassign
	}
	return nil
}

// reassign moves one work item inside an update closure; it reports whether anything changed.
func reassign(w *workitem.WorkItem, to, by, reason string, now time.Time) (bool, error) {
	old := w.AssignedToMembershipID()
	if err := w.Reassign(to, by, reason, now); err != nil {
		return false, err
	}
	return w.AssignedToMembershipID() != old, nil // unchanged = idempotent
}
