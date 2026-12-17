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

func TestAutoCompleteBySource_NoMatch(t *testing.T) {
	t.Parallel()
	now := fixedNow
	tenantID := tenant.ID(uuid.New().String())
	actor := uuid.New().String()

	repo := workitemtest.NewFakeRepository()
	h := command.NewAutoCompleteBySourceHandler(repo, func() time.Time { return now })
	out, err := h.Handle(t.Context(), command.AutoCompleteBySourceCommand{
		TenantID:         tenantID,
		SourceEntityType: "call_log",
		SourceEntityID:   uuid.New().String(),
		ActorID:          actor,
	})
	require.NoError(t, err)
	require.True(t, out.NoMatch)
}

func TestAutoCompleteBySource_CompletesExisting(t *testing.T) {
	t.Parallel()
	now := fixedNow
	tenantID := tenant.ID(uuid.New().String())
	logger := uuid.New().String()
	callID := uuid.New().String()
	wid := workitem.ID(uuid.New().String())

	repo := workitemtest.NewFakeRepository()
	w, err := workitem.NewAutoCreated(workitem.AutoCreateParams{
		ID: wid, TenantID: tenantID, Type: workitem.TypeFollowUp, Priority: workitem.PriorityHigh, Title: "Follow up",
		AssignedToMembershipID: logger, AssignedByMembershipID: logger, CreatedByMembershipID: logger,
		DueAt: now.Add(time.Hour), Now: now,
		Source: workitem.Source{Module: "crm", EntityType: "call_log", EntityID: callID},
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), w))

	h := command.NewAutoCompleteBySourceHandler(repo, func() time.Time { return now })
	out, err := h.Handle(t.Context(), command.AutoCompleteBySourceCommand{
		TenantID:         tenantID,
		SourceEntityType: "call_log",
		SourceEntityID:   callID,
		ActorID:          logger,
	})
	require.NoError(t, err)
	require.False(t, out.NoMatch)
	require.Equal(t, wid, out.WorkItemID)
	require.Equal(t, workitem.StateCompleted, repo.ByID[wid].State())
}
