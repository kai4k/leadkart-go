package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem/workitemtest"
)

func TestAutoCreateChequeFollowUpHandler_CreatesOnceAndRefusesIncompleteCommands(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	repo := workitemtest.NewFakeRepository()
	h := command.NewAutoCreateChequeFollowUpHandler(repo, func() time.Time { return at }, func() workitem.ID { return workitem.ID(uuid.NewString()) })
	cmd := command.AutoCreateChequeFollowUpCommand{
		TenantID: tenancy.ID(uuid.NewString()), SourceEntityType: "cheque_demand_notice", ChequeID: uuid.NewString(), LeadID: uuid.NewString(),
		AssignedTo: uuid.NewString(), Title: "Send the demand notice", DueAt: at.AddDate(0, 0, 30),
	}
	first, err := h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.False(t, first.AlreadyExisted)
	again, err := h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.True(t, again.AlreadyExisted, "the source pair makes a replay a no-op")
	require.Equal(t, first.WorkItemID, again.WorkItemID)
	require.Len(t, repo.ByID, 1)

	for name, bad := range map[string]command.AutoCreateChequeFollowUpCommand{
		"no tenant":   {SourceEntityType: cmd.SourceEntityType, ChequeID: cmd.ChequeID, AssignedTo: cmd.AssignedTo, Title: "t", DueAt: at},
		"no source":   {TenantID: cmd.TenantID, AssignedTo: cmd.AssignedTo, Title: "t", DueAt: at},
		"no assignee": {TenantID: cmd.TenantID, SourceEntityType: cmd.SourceEntityType, ChequeID: cmd.ChequeID, Title: "t", DueAt: at},
		"no due date": {TenantID: cmd.TenantID, SourceEntityType: cmd.SourceEntityType, ChequeID: cmd.ChequeID, AssignedTo: cmd.AssignedTo, Title: "t"},
	} {
		_, err := h.Handle(t.Context(), bad)
		require.Error(t, err, name)
	}
}

type unreadableSources struct{ *workitemtest.FakeRepository }

var errSourceRead = errors.New("read failed")

func (unreadableSources) GetOpenBySource(context.Context, tenancy.ID, string, string) (*workitem.WorkItem, error) {
	return nil, errSourceRead
}

func TestAutoCreateChequeFollowUpHandler_AFailedLookupIsReturned(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	repo := unreadableSources{workitemtest.NewFakeRepository()}
	h := command.NewAutoCreateChequeFollowUpHandler(repo, func() time.Time { return at }, func() workitem.ID { return workitem.ID(uuid.NewString()) })
	cmd := command.AutoCreateChequeFollowUpCommand{
		TenantID: tenancy.ID(uuid.NewString()), SourceEntityType: "cheque_demand_notice", ChequeID: uuid.NewString(), LeadID: uuid.NewString(),
		AssignedTo: uuid.NewString(), Title: "Send the demand notice", DueAt: at.AddDate(0, 0, 30),
	}
	_, err := h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	_, err = h.Handle(t.Context(), cmd)
	require.ErrorIs(t, err, errSourceRead, "the event must be redelivered, not dropped")
}
