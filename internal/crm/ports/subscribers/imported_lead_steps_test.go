package subscribers_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote/leadnotetest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type stepsHeld struct {
	steps map[string]command.PendingStep
}

func (s *stepsHeld) PendingSteps(_ context.Context, _ tenant.ID, ids []string) ([]command.PendingStep, error) {
	var out []command.PendingStep
	for _, id := range ids {
		if st, ok := s.steps[id]; ok {
			out = append(out, st)
		}
	}
	return out, nil
}

func (s *stepsHeld) ClearStep(_ context.Context, _ tenant.ID, id string) error {
	delete(s.steps, id)
	return nil
}

// A staff import keeps a lead's step on the lead (nobody to file it under). When the owner is given the lead
// (crm.lead_assigned.v1, reason import: owner) the owner files the note and gets the one reminder, once, however
// often the event arrives; any other assignment changes nothing.
func TestImportedLeadSteps_TheOwnerJoiningLaterFilesTheStep(t *testing.T) {
	t.Parallel()
	ten := uuid.New()
	tid := tenant.ID(ten.String())
	leadID, owner := uuid.New(), uuid.New()
	due := time.Date(2027, 1, 5, 4, 30, 0, 0, time.UTC)
	store := &stepsHeld{steps: map[string]command.PendingStep{leadID.String(): {LeadID: leadID.String(), Note: "call after Diwali", FollowUpAt: due,
		ImportID: uuid.New(), SourceKey: "L1", Stage: string(crmlead.StageNew)}}}
	leads, notes, reminders := crmleadtest.NewFakeRepository(), leadnotetest.NewFakeRepository(), remindertest.NewFakeRepository()
	l, err := crmlead.NewImportedLead(crmlead.ID(leadID.String()), tid, crmlead.Profile{ContactName: "Asha"}, bulkimport.Origin{ImportID: uuid.New(), SourceKey: "L1"},
		crmlead.ImportedState{Stage: crmlead.StageNew, Temperature: crmlead.TemperatureWarm}, "", uuid.New(), due)
	require.NoError(t, err)
	require.NoError(t, leads.Add(t.Context(), l))
	ctx := tenancy.WithID(t.Context(), tenancy.ID(ten.String()))
	now := func() time.Time { return due }
	create := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, now, func() reminder.ID { return reminder.ID(uuid.NewString()) })
	sub := subscribers.NewImportedLeadStepsSubscriber(command.NewApplyImportedLeadStepsHandler(store, notes, create, now, func() leadnote.ID { return leadnote.ID(uuid.NewString()) }))

	assigned := func(reason string) *integrationevents.CrmLeadAssignedV1 {
		return &integrationevents.CrmLeadAssignedV1{LeadID: leadID, TenantIDClaim: ten, AssigneeMembershipID: owner, Reason: reason}
	}
	require.NoError(t, sub.HandleAssigned(ctx, assigned("handover")))
	require.Len(t, store.steps, 1, "an ordinary assignment leaves the step")

	require.NoError(t, leads.UpdateByID(t.Context(), tid, crmlead.ID(leadID.String()), func(l *crmlead.CrmLead) (bool, error) {
		return true, l.Assign(owner.String(), owner.String(), crmlead.ReasonImportOwner, due)
	}))
	store.steps[leadID.String()] = command.PendingStep{LeadID: leadID.String(), Note: "call after Diwali", FollowUpAt: due, Owner: owner.String(),
		ImportID: uuid.New(), SourceKey: "L1", Stage: string(crmlead.StageNew)}
	require.NoError(t, sub.HandleAssigned(ctx, assigned(crmlead.ReasonImportOwner)))
	require.NoError(t, sub.HandleAssigned(ctx, assigned(crmlead.ReasonImportOwner)))
	require.Empty(t, store.steps)
	require.Len(t, notes.Notes, 1)
	require.Equal(t, owner.String(), notes.Notes[0].CreatedByMembershipID())
	require.Len(t, reminders.ByID, 1)
	for _, r := range reminders.ByID {
		require.Equal(t, owner.String(), r.AssignedToMembershipID())
	}
}
