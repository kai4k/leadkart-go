package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// CreateWorkItemCommand carries a manual create-task request from
// the HTTP handler.
type CreateWorkItemCommand struct {
	TenantID               tenancy.ID
	Type                   workitem.Type
	Priority               workitem.Priority
	Title                  string
	Description            string
	AssignedToMembershipID string
	AssignedByMembershipID string // the actor; the HTTP layer pulls from JWT
	BatchID                string
	DueAt                  time.Time
	ReviewRequired         bool
	ReviewerMembershipID   string // optional: defaults to the assigner, else the assignee's manager
	RemindBeforeMinutes    int
	// SeriesID and OccurrenceDate are set only for a task a recurring series raises.
	SeriesID       string
	OccurrenceDate time.Time
}

// CreateWorkItemResult returns the new work-item ID.
type CreateWorkItemResult struct {
	WorkItemID workitem.ID
}

// CreateWorkItemHandler runs the create-task flow.
type CreateWorkItemHandler struct {
	repo          workitem.Repository
	memberships   MembershipReader
	now           func() time.Time
	newWorkItemID func() workitem.ID
}

// NewCreateWorkItemHandler wires the handler.
//
// newWorkItemID is the WorkItem ID factory per the
// TestArch_HandlersInjectIDFactory discipline. Production passes
// `func() workitem.ID { return workitem.ID(ids.NewV7().String()) }`;
// tests inject a deterministic counter so the minted ID is pinnable.
func NewCreateWorkItemHandler(
	repo workitem.Repository,
	memberships MembershipReader,
	now func() time.Time,
	newWorkItemID func() workitem.ID,
) CreateWorkItemHandler {
	if repo == nil {
		panic("command: NewCreateWorkItemHandler repo required")
	}
	if memberships == nil {
		panic("command: NewCreateWorkItemHandler memberships required")
	}
	if newWorkItemID == nil {
		panic("command: NewCreateWorkItemHandler newWorkItemID required")
	}
	if now == nil {
		panic("command: NewCreateWorkItemHandler now required")
	}
	return CreateWorkItemHandler{repo: repo, memberships: memberships, now: now, newWorkItemID: newWorkItemID}
}

// Handle persists the work item + emits the V1 event via the
// repository's outbox drain.
func (h CreateWorkItemHandler) Handle(ctx context.Context, cmd CreateWorkItemCommand) (CreateWorkItemResult, error) {
	if cmd.TenantID.IsZero() {
		return CreateWorkItemResult{}, errors.New("tasks create: tenant id required")
	}
	if cmd.AssignedToMembershipID == "" {
		return CreateWorkItemResult{}, errors.New("tasks create: assignee membership id required")
	}
	if cmd.AssignedByMembershipID == "" {
		return CreateWorkItemResult{}, errors.New("tasks create: assigned-by membership id required")
	}
	// Active-membership check — refuse creating tasks targeting a
	// deactivated / non-existent membership in the tenant.
	ok, err := h.memberships.ExistsCurrentInTenant(ctx, cmd.TenantID, cmd.AssignedToMembershipID)
	if err != nil {
		return CreateWorkItemResult{}, fmt.Errorf("tasks create: membership probe: %w", err)
	}
	if !ok {
		return CreateWorkItemResult{}, ErrInvalidAssignee
	}

	reviewer, err := resolveReviewer(ctx, h.memberships, cmd.TenantID, cmd.ReviewRequired,
		cmd.ReviewerMembershipID, cmd.AssignedByMembershipID, cmd.AssignedToMembershipID)
	if err != nil {
		return CreateWorkItemResult{}, err
	}

	now := h.now()
	w, err := workitem.NewManual(workitem.NewParams{
		ID:                     h.newWorkItemID(),
		TenantID:               cmd.TenantID,
		Type:                   cmd.Type,
		Priority:               cmd.Priority,
		Title:                  cmd.Title,
		Description:            cmd.Description,
		AssignedToMembershipID: cmd.AssignedToMembershipID,
		AssignedByMembershipID: cmd.AssignedByMembershipID,
		CreatedByMembershipID:  cmd.AssignedByMembershipID, // creator = the actor
		DueAt:                  cmd.DueAt,
		BatchID:                cmd.BatchID,
		ReviewRequired:         cmd.ReviewRequired,
		ReviewerID:             reviewer,
		RemindBeforeMinutes:    cmd.RemindBeforeMinutes,
		SeriesID:               cmd.SeriesID,
		OccurrenceDate:         cmd.OccurrenceDate,
		Now:                    now,
	})
	if err != nil {
		return CreateWorkItemResult{}, fmt.Errorf("tasks create: factory: %w", err)
	}
	if err := h.repo.Add(ctx, w); err != nil {
		return CreateWorkItemResult{}, fmt.Errorf("tasks create: persist: %w", err)
	}
	return CreateWorkItemResult{WorkItemID: w.ID()}, nil
}

// resolveReviewer picks the reviewer of a task that needs one: the named member, else the assigner, else
// (on a self-assigned task) the assignee's manager.
func resolveReviewer(ctx context.Context, members MembershipReader, tenantID tenancy.ID, required bool, named, assigner, assignee string) (string, error) {
	if !required {
		return "", nil
	}
	if named == "" && assigner != assignee {
		return assigner, nil
	}
	if named == "" {
		manager, err := members.ManagerOf(ctx, tenantID, assignee)
		if err != nil {
			return "", fmt.Errorf("tasks reviewer: manager: %w", err)
		}
		if manager == "" {
			return "", workitem.ErrReviewerRequired
		}
		return manager, nil
	}
	ok, err := members.ExistsCurrentInTenant(ctx, tenantID, named)
	if err != nil {
		return "", fmt.Errorf("tasks reviewer: probe: %w", err)
	}
	if !ok {
		return "", workitem.ErrReviewerRequired
	}
	return named, nil
}
