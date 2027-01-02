package subscribers_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/analytics/app/command"
	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/analytics/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

type recorded struct {
	activity.Store
	facts []activity.Fact
}

func (r *recorded) AddMany(_ context.Context, _ tenancy.ID, facts []activity.Fact) error {
	r.facts = append(r.facts, facts...)
	return nil
}

// CRM says which calls were connected; analytics does not judge the outcome itself.
func TestCallLogged_RecordsWhetherTheCallConnected(t *testing.T) {
	t.Parallel()
	company := uuid.New()
	at := time.Date(2027, 1, 5, 6, 0, 0, 0, time.UTC)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(company.String()))
	var got recorded
	s := subscribers.NewFactsSubscriber(command.NewRecordFactsHandler(&got))

	require.NoError(t, s.CallLogged(ctx, &crmevents.CrmCallLoggedV1{TenantIDClaim: company, CallID: uuid.New(), OccurredAtUTC: at, Outcome: "a_new_outcome", Connected: true}))
	require.NoError(t, s.CallLogged(ctx, &crmevents.CrmCallLoggedV1{TenantIDClaim: company, CallID: uuid.New(), OccurredAtUTC: at, Outcome: "connected"}))

	require.Equal(t, activity.DetailConnected, got.facts[0].Detail)
	require.Empty(t, got.facts[1].Detail)
}

// A receipt whose received date cannot be read is refused, never filed under the recording day.
func TestReceiptRecorded_ABadReceivedDateIsRefused(t *testing.T) {
	t.Parallel()
	company := uuid.New()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(company.String()))
	var got recorded
	s := subscribers.NewFactsSubscriber(command.NewRecordFactsHandler(&got))

	err := s.ReceiptRecorded(ctx, &ordersevents.ReceiptRecordedV2{TenantIDClaim: company, ReceiptID: uuid.NewString(), ReceivedOn: "10/03/2031", OccurredAtUTC: time.Date(2031, 3, 10, 9, 0, 0, 0, time.UTC)})

	require.True(t, messaging.IsNonRetryable(err), "got %v", err)
	require.Empty(t, got.facts)
}
