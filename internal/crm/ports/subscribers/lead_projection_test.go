package subscribers_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type fakeProjection struct {
	contacted  []time.Time
	recomputed []crmlead.ID
}

func (f *fakeProjection) SetLastContacted(_ context.Context, _ tenant.ID, _ crmlead.ID, at time.Time) error {
	f.contacted = append(f.contacted, at)
	return nil
}

func (f *fakeProjection) RecomputeNextFollowUp(_ context.Context, _ tenant.ID, l crmlead.ID) error {
	f.recomputed = append(f.recomputed, l)
	return nil
}

func TestLeadProjection_CallLoggedSetsLastContactedAtTheCallTime(t *testing.T) {
	t.Parallel()
	p := &fakeProjection{}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(t, subscribers.NewLeadProjectionSubscriber(p).HandleCallLogged(t.Context(),
		&integrationevents.CrmCallLoggedV1{TenantIDClaim: uuid.New(), LeadID: uuid.New(), OccurredAtUTC: at}))
	require.Equal(t, []time.Time{at}, p.contacted)
}

func TestNextFollowUp_ReminderMovedRecomputesBothLeads(t *testing.T) {
	t.Parallel()
	p := &fakeProjection{}
	to, from := uuid.New(), uuid.New()
	s := subscribers.NewLeadProjectionSubscriber(p)
	require.NoError(t, s.HandleReminderReassigned(t.Context(), &integrationevents.CrmReminderReassignedV1{TenantIDClaim: uuid.New(), LeadID: to, FromLeadID: from}))
	require.Equal(t, []crmlead.ID{crmlead.ID(to.String()), crmlead.ID(from.String())}, p.recomputed)

	p.recomputed = nil // a reassignment that did not move between leads names one
	require.NoError(t, s.HandleReminderReassigned(t.Context(), &integrationevents.CrmReminderReassignedV1{TenantIDClaim: uuid.New(), LeadID: to}))
	require.Equal(t, []crmlead.ID{crmlead.ID(to.String())}, p.recomputed)
}

func TestNextFollowUp_EveryReminderEventRecomputesItsLead(t *testing.T) {
	t.Parallel()
	p := &fakeProjection{}
	s := subscribers.NewLeadProjectionSubscriber(p)
	lead, ten := uuid.New(), uuid.New()
	require.NoError(t, s.HandleReminderCreated(t.Context(), &integrationevents.CrmReminderCreatedV1{TenantIDClaim: ten, LeadID: lead}))
	require.NoError(t, s.HandleReminderMarkedSent(t.Context(), &integrationevents.CrmReminderMarkedSentV1{TenantIDClaim: ten, LeadID: lead}))
	require.NoError(t, s.HandleReminderCancelled(t.Context(), &integrationevents.CrmReminderCancelledV1{TenantIDClaim: ten, LeadID: lead}))
	require.NoError(t, s.HandleReminderRescheduled(t.Context(), &integrationevents.CrmReminderRescheduledV1{TenantIDClaim: ten, LeadID: lead}))
	require.Len(t, p.recomputed, 4)
}

func TestLeadProjection_ImportedCallsRaiseLastContactedOfEachLeadTouched(t *testing.T) {
	t.Parallel()
	p := &fakeProjection{}
	a, b := time.Date(2026, 11, 1, 4, 30, 0, 0, time.UTC), time.Date(2026, 11, 9, 4, 30, 0, 0, time.UTC)
	require.NoError(t, subscribers.NewLeadProjectionSubscriber(p).HandleFollowUpsImported(t.Context(),
		&integrationevents.FollowUpsImportedV1{TenantIDClaim: uuid.New(),
			Touches: []integrationevents.FollowUpTouch{{LeadID: uuid.New(), At: a}, {LeadID: uuid.New(), At: b}}}))
	require.Equal(t, []time.Time{a, b}, p.contacted)
}
