package integrationevents_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries"
	"github.com/leadkart/leadkart-go/internal/tasks/integrationevents"
)

// A series paused because a member left has no acting member.
func TestFromDomainEvent_SeriesPausedByADeparture(t *testing.T) {
	t.Parallel()

	got, err := integrationevents.FromDomainEvent(taskseries.PausedEvent{
		SeriesID: taskseries.ID(uuid.NewString()), TenantID: tenancy.ID(uuid.NewString()), At: time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC),
	})

	require.NoError(t, err)
	assert.Equal(t, uuid.Nil, got.(integrationevents.TaskSeriesPausedV1).ActorMembershipID)
}
