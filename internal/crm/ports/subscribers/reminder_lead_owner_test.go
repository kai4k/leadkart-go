package subscribers_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type fakeOwnerProjection struct {
	leads []crmlead.ID
	err   error
}

func (f *fakeOwnerProjection) ProjectLeadOwner(_ context.Context, _ tenant.ID, l crmlead.ID) error {
	f.leads = append(f.leads, l)
	return f.err
}

// Fix wave 2 F1: an assignment (single, bulk, hand-over or owner claim: all raise crm.lead_assigned.v1) re-projects
// the owner of that one lead's reminders. The event names the lead only: the owner is read from the lead when it runs.
func TestReminderLeadOwner_AnAssignmentProjectsThatLeadOnly(t *testing.T) {
	t.Parallel()
	p := &fakeOwnerProjection{}
	lead := uuid.New()
	require.NoError(t, subscribers.NewReminderLeadOwnerSubscriber(p).HandleLeadAssigned(t.Context(),
		&integrationevents.CrmLeadAssignedV1{TenantIDClaim: uuid.New(), LeadID: lead, AssigneeMembershipID: uuid.New()}))
	require.Equal(t, []crmlead.ID{crmlead.ID(lead.String())}, p.leads)
}

func TestReminderLeadOwner_AFailureIsRetried(t *testing.T) {
	t.Parallel()
	boom := errors.New("db down")
	err := subscribers.NewReminderLeadOwnerSubscriber(&fakeOwnerProjection{err: boom}).HandleLeadAssigned(t.Context(),
		&integrationevents.CrmLeadAssignedV1{TenantIDClaim: uuid.New(), LeadID: uuid.New()})
	require.ErrorIs(t, err, boom)
}

func TestReminderLeadOwner_IsRegisteredReplaySafe(t *testing.T) {
	t.Parallel()
	hs := subscribers.ReminderLeadOwnerHandlers(subscribers.NewReminderLeadOwnerSubscriber(&fakeOwnerProjection{}))
	require.Len(t, hs, 1)
	require.Equal(t, subscribers.HandlerReminderLeadOwner, hs[0].HandlerName())
	require.Equal(t, []string{subscribers.HandlerReminderLeadOwner}, messaging.ReplaySafeHandlerNames(hs))
}
