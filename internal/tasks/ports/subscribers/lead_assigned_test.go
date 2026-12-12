package subscribers_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem/workitemtest"
	"github.com/leadkart/leadkart-go/internal/tasks/ports/subscribers"
)

func TestLeadAssigned_MovesTheLeadsOpenTasksAndIgnoresAFirstAssignment(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	repo := workitemtest.NewFakeRepository()
	tid, lead, from, to, by := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	wid := workitem.ID(uuid.NewString())
	w, err := workitem.NewAutoCreated(workitem.AutoCreateParams{
		ID: wid, TenantID: tenant.ID(tid.String()), Type: workitem.TypeCallbackReminder, Title: "Callback",
		AssignedToMembershipID: from.String(), AssignedByMembershipID: from.String(), CreatedByMembershipID: from.String(),
		DueAt: now.Add(time.Hour), Now: now, LeadID: lead.String(),
		Source: workitem.Source{Module: "crm", EntityType: "call_log", EntityID: uuid.NewString()},
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), w))
	sub := subscribers.NewLeadAssignedSubscriber(command.NewMoveLeadWorkItemsHandler(repo, workitemtest.NewFakeLeadOwnership(), func() time.Time { return now }), slog.New(slog.NewTextHandler(io.Discard, nil)))

	first := &integrationevents.CrmLeadAssignedV1{LeadID: lead, TenantIDClaim: tid, AssigneeMembershipID: to, AssignedByMembershipID: by}
	require.NoError(t, sub.Handle(t.Context(), first))
	require.Equal(t, from.String(), repo.ByID[wid].AssignedToMembershipID(), "a first assignment has no previous holder")

	moved := &integrationevents.CrmLeadAssignedV1{LeadID: lead, TenantIDClaim: tid, PreviousAssignee: from, AssigneeMembershipID: to, AssignedByMembershipID: by, Reason: "leaver"}
	require.NoError(t, sub.Handle(t.Context(), moved))
	require.Equal(t, to.String(), repo.ByID[wid].AssignedToMembershipID())
	require.NoError(t, sub.Handle(t.Context(), moved), "replay is a no-op")
}

// A move platform staff made names the operator and no member: the event's zero AssignedBy reads as
// staff, never as a member whose id is the zero UUID.
func TestWorkItemAssigned_StaffMoveHasNoActor(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	repo := workitemtest.NewFakeRepository()
	tid, lead, from, to, operator := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	wid := workitem.ID(uuid.NewString())
	w, err := workitem.NewAutoCreated(workitem.AutoCreateParams{
		ID: wid, TenantID: tenant.ID(tid.String()), Type: workitem.TypeCallbackReminder, Title: "Callback",
		AssignedToMembershipID: from.String(), AssignedByMembershipID: from.String(), CreatedByMembershipID: from.String(),
		DueAt: now.Add(time.Hour), Now: now, LeadID: lead.String(),
		Source: workitem.Source{Module: "crm", EntityType: "call_log", EntityID: uuid.NewString()},
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), w))
	sub := subscribers.NewLeadAssignedSubscriber(command.NewMoveLeadWorkItemsHandler(repo, workitemtest.NewFakeLeadOwnership(), func() time.Time { return now }), slog.New(slog.NewTextHandler(io.Discard, nil)))

	staff := &integrationevents.CrmLeadAssignedV1{LeadID: lead, TenantIDClaim: tid, PreviousAssignee: from, AssigneeMembershipID: to, ActOperatorID: operator, Reason: "staff move"}
	require.NoError(t, sub.Handle(t.Context(), staff))
	got := repo.ByID[wid]
	require.Equal(t, to.String(), got.AssignedToMembershipID(), "the task follows the lead")
	var assigned []workitem.ReassignedEvent
	for _, e := range repo.EmittedEventsByID[wid] {
		if r, ok := e.(workitem.ReassignedEvent); ok {
			assigned = append(assigned, r)
		}
	}
	require.Len(t, assigned, 1)
	require.Empty(t, assigned[0].ReassignedByMembershipID, "a staff move names no member")
	require.Equal(t, operator.String(), assigned[0].ActOperatorID, "it names the operator")
}
