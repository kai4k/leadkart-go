package integrationevents_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// The edit event names its time like every other platform event (occurred_at_utc), and carries no value of the form.
func TestUnverifiedContactEdited_NamesItsTimeOccurredAtUTC(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	ev, err := integrationevents.FromDomainEvent(unverifiedcontact.EditedEvent{ContactID: "c1", By: "m1", MobileChanged: true, At: at})
	require.NoError(t, err)
	require.True(t, at.Equal(ev.OccurredAt()))
	raw, err := json.Marshal(ev)
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(raw, &m))
	require.Equal(t, "2026-12-18T10:00:00Z", m["occurred_at_utc"])
	require.NotContains(t, m, "edited_at")
}
