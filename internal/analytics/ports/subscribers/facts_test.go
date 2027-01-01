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
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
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
