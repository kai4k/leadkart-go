package command_test

import (
	"context"
	"sync/atomic"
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

// txSpyRepo marks the span of every UpdateByID closure, which in production is the open transaction.
type txSpyRepo struct {
	workitem.Repository
	inClosure atomic.Bool
}

func (r *txSpyRepo) UpdateByID(ctx context.Context, tid tenant.ID, id workitem.ID, fn func(*workitem.WorkItem) (bool, error)) error {
	return r.Repository.UpdateByID(ctx, tid, id, func(w *workitem.WorkItem) (bool, error) {
		r.inClosure.Store(true)
		defer r.inClosure.Store(false)
		return fn(w)
	})
}

type spyMemberships struct {
	inner  *fakeMemberships
	repo   *txSpyRepo
	nested bool
}

func (m *spyMemberships) ExistsActiveInTenant(ctx context.Context, tid tenant.ID, id string) (bool, error) {
	m.nested = m.nested || m.repo.inClosure.Load()
	return m.inner.ExistsActiveInTenant(ctx, tid, id)
}

type spyHierarchy struct {
	inner  *fakeHierarchy
	repo   *txSpyRepo
	nested bool
}

func (h *spyHierarchy) ListSubordinateMembershipIDs(ctx context.Context, tid tenant.ID, id string) ([]string, error) {
	h.nested = h.nested || h.repo.inClosure.Load()
	return h.inner.ListSubordinateMembershipIDs(ctx, tid, id)
}

// Review G4 scope I-3 (and lifecycle I-1): the target of a reassignment is decided BEFORE the
// update transaction opens, so no membership probe or tree walk takes a second pool connection
// while the work item's connection is held. The answer order (not found, then the target) holds.
func TestReassignWorkItem_TargetIsDecidedBeforeTheTransaction(t *testing.T) {
	t.Parallel()
	f := newScopeFixture(t)
	repo := &txSpyRepo{Repository: f.repo}
	mem := &spyMemberships{inner: newFakeMemberships(f.owner, f.target), repo: repo}
	hier := &spyHierarchy{inner: &fakeHierarchy{Subordinates: map[string][]string{f.owner: {f.owner, f.target}}}, repo: repo}
	h := command.NewReassignWorkItemHandler(repo, hier, mem, func() time.Time { return fixedNow })

	require.NoError(t, h.Handle(t.Context(), command.ReassignWorkItemCommand{
		TenantID: f.tenantID, WorkItemID: f.wid, NewAssigneeMembershipID: f.target, ReassignedByMembershipID: f.owner,
		OnlyVisibleTo: &command.Visibility{Members: []string{f.owner}}}))
	require.False(t, mem.nested, "the membership probe ran inside the update transaction")
	require.False(t, hier.nested, "the tree walk ran inside the update transaction")
	require.Equal(t, f.target, f.repo.ByID[f.wid].AssignedToMembershipID())

	// out of scope: still 404 even though the target is bad
	g := newScopeFixture(t)
	err := command.NewReassignWorkItemHandler(&txSpyRepo{Repository: g.repo}, hier, mem, func() time.Time { return fixedNow }).
		Handle(t.Context(), command.ReassignWorkItemCommand{
			TenantID: g.tenantID, WorkItemID: g.wid, NewAssigneeMembershipID: uuid.NewString(), ReassignedByMembershipID: f.owner,
			OnlyVisibleTo: &command.Visibility{Members: []string{uuid.NewString()}}})
	require.ErrorIs(t, err, command.ErrWorkItemNotFound)
}
