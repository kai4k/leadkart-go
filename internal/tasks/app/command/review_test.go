package command_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem/workitemtest"
)

func TestCreateWorkItem_ReviewerDefaults(t *testing.T) {
	t.Parallel()
	assigner, assignee, manager := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for name, tc := range map[string]struct {
		assignedBy, named, manager, want string
		err                              error
	}{
		"the assigner":                  {assignedBy: assigner, manager: manager, want: assigner},
		"the manager of a self task":    {assignedBy: assignee, manager: manager, want: manager},
		"nobody to review":              {assignedBy: assignee, err: workitem.ErrReviewerRequired},
		"a named reviewer who has left": {assignedBy: assigner, named: uuid.NewString(), err: workitem.ErrReviewerRequired},
		"the assignee named":            {assignedBy: assigner, named: assignee, err: workitem.ErrSelfDecision},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := workitemtest.NewFakeRepository()
			members := newFakeMemberships(assignee, manager)
			members.Managers = map[string]string{assignee: tc.manager}
			id := workitem.ID(uuid.NewString())
			h := command.NewCreateWorkItemHandler(repo, members, func() time.Time { return fixedNow }, func() workitem.ID { return id })
			_, err := h.Handle(t.Context(), command.CreateWorkItemCommand{
				TenantID: tenancy.ID(uuid.NewString()), Type: workitem.TypeManual, Title: "Count stock",
				AssignedToMembershipID: assignee, AssignedByMembershipID: tc.assignedBy, DueAt: fixedNow.Add(time.Hour),
				ReviewRequired: true, ReviewerMembershipID: tc.named,
			})
			require.ErrorIs(t, err, tc.err)
			if tc.err == nil {
				require.Equal(t, tc.want, repo.ByID[id].ReviewerID())
			}
		})
	}
}

func TestReview_OutOfReachIs404AndSelfIsRefused(t *testing.T) {
	t.Parallel()
	tenantID, assignee, reviewer, other := tenancy.ID(uuid.NewString()), uuid.NewString(), uuid.NewString(), uuid.NewString()
	id := workitem.ID(uuid.NewString())
	repo := workitemtest.NewFakeRepository()
	now := func() time.Time { return fixedNow }
	_, err := command.NewCreateWorkItemHandler(repo, newFakeMemberships(assignee, reviewer), now, func() workitem.ID { return id }).
		Handle(t.Context(), command.CreateWorkItemCommand{
			TenantID: tenantID, Type: workitem.TypeManual, Title: "Count stock", AssignedToMembershipID: assignee,
			AssignedByMembershipID: reviewer, DueAt: fixedNow.Add(time.Hour), ReviewRequired: true,
		})
	require.NoError(t, err)
	require.NoError(t, command.NewSubmitWorkItemHandler(repo, now).Handle(t.Context(),
		command.SubmitWorkItemCommand{TenantID: tenantID, WorkItemID: id, ActorID: assignee}))

	approve := command.NewApproveWorkItemHandler(repo, now)
	cmd := command.ReviewDecisionCommand{TenantID: tenantID, WorkItemID: id, ActorID: other, OnlyVisibleTo: &command.Visibility{Members: []string{other}}}
	require.ErrorIs(t, approve.Handle(t.Context(), cmd), command.ErrWorkItemNotFound)
	cmd.OnlyVisibleTo = &command.Visibility{Members: []string{other, assignee}}
	require.ErrorIs(t, approve.Handle(t.Context(), cmd), workitem.ErrNotReviewer)
	cmd.ActorID = assignee
	require.ErrorIs(t, approve.Handle(t.Context(), cmd), workitem.ErrSelfDecision)
	cmd.ActorID, cmd.MayDecideFor = other, mayAssign(assignee)
	require.NoError(t, approve.Handle(t.Context(), cmd))
}
