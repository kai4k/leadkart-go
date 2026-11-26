package command_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem/workitemtest"
)

// ADR 0076 W8: the scope check runs inside the command, on the row the command locks, so a
// reassignment that lands between a pre-read and the write cannot slip an out-of-scope task
// through. The answer order is scope (not found) first, then the target (W5), then the reason.

type scopeFixture struct {
	tenantID tenant.ID
	owner    string
	stranger string
	target   string
	repo     *workitemtest.FakeRepository
	wid      workitem.ID
}

func newScopeFixture(t *testing.T) scopeFixture {
	t.Helper()
	f := scopeFixture{
		tenantID: tenant.ID(uuid.NewString()), owner: uuid.NewString(),
		stranger: uuid.NewString(), target: uuid.NewString(),
		repo: workitemtest.NewFakeRepository(), wid: workitem.ID(uuid.NewString()),
	}
	wi, err := workitem.NewManual(workitem.NewParams{
		ID: f.wid, TenantID: f.tenantID, Type: workitem.TypeFollowUp, Priority: workitem.PriorityMedium, Title: "Call",
		AssignedToMembershipID: f.owner, AssignedByMembershipID: f.owner, CreatedByMembershipID: f.owner,
		DueAt: fixedNow.Add(48 * time.Hour), Now: fixedNow,
	})
	require.NoError(t, err)
	require.NoError(t, f.repo.Add(t.Context(), wi))
	return f
}

func TestWorkItemCommands_ScopeIsCheckedInsideTheCommand(t *testing.T) {
	t.Parallel()
	now := func() time.Time { return fixedNow }
	nobody := &command.Visibility{Members: []string{uuid.NewString()}}
	f := newScopeFixture(t)
	hier := &fakeHierarchy{Subordinates: map[string][]string{f.stranger: {f.stranger, f.target}}}
	mem := newFakeMemberships(f.owner, f.stranger, f.target)

	cases := []struct {
		name string
		run  func() error
	}{
		{"start", func() error {
			return command.NewStartWorkItemHandler(f.repo, now).Handle(t.Context(), command.StartWorkItemCommand{
				TenantID: f.tenantID, WorkItemID: f.wid, ActorID: f.stranger, OnlyVisibleTo: nobody})
		}},
		{"complete", func() error {
			return command.NewCompleteWorkItemHandler(f.repo, now).Handle(t.Context(), command.CompleteWorkItemCommand{
				TenantID: f.tenantID, WorkItemID: f.wid, ActorID: f.stranger, OnlyVisibleTo: nobody})
		}},
		{"cancel with a missing reason is still not found", func() error {
			return command.NewCancelWorkItemHandler(f.repo, now).Handle(t.Context(), command.CancelWorkItemCommand{
				TenantID: f.tenantID, WorkItemID: f.wid, ActorID: f.stranger, OnlyVisibleTo: nobody})
		}},
		{"reassign to a bad target is still not found", func() error {
			return command.NewReassignWorkItemHandler(f.repo, hier, mem, now).Handle(t.Context(), command.ReassignWorkItemCommand{
				TenantID: f.tenantID, WorkItemID: f.wid, NewAssigneeMembershipID: uuid.NewString(),
				ReassignedByMembershipID: f.stranger, OnlyVisibleTo: nobody})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.ErrorIs(t, tc.run(), command.ErrWorkItemNotFound)
			require.Equal(t, f.owner, f.repo.ByID[f.wid].AssignedToMembershipID())
			require.Equal(t, workitem.StatePending, f.repo.ByID[f.wid].State())
		})
	}
}

func TestWorkItemCommands_InScopeWorksAndAssignerSeesTheItem(t *testing.T) {
	t.Parallel()
	now := func() time.Time { return fixedNow }
	f := newScopeFixture(t)
	byOwner := &command.Visibility{AssignedBy: f.owner}
	err := command.NewStartWorkItemHandler(f.repo, now).Handle(t.Context(), command.StartWorkItemCommand{
		TenantID: f.tenantID, WorkItemID: f.wid, ActorID: f.owner, OnlyVisibleTo: byOwner})
	require.NoError(t, err)
	require.Equal(t, workitem.StateInProgress, f.repo.ByID[f.wid].State())

	err = command.NewCancelWorkItemHandler(f.repo, now).Handle(t.Context(), command.CancelWorkItemCommand{
		TenantID: f.tenantID, WorkItemID: f.wid, ActorID: f.owner, OnlyVisibleTo: &command.Visibility{Members: []string{f.owner}}})
	require.ErrorIs(t, err, command.ErrReasonRequired)
}
