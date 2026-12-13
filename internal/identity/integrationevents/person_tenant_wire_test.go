package integrationevents_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

func wireOf(t *testing.T, ev any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(ev)
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(raw, &m))
	return m
}

// The person events name their company as a uuid.UUID, a string on the wire (ADR 0082); a staff
// re-address of a person in every company carries no tenant, so the key is absent (a uuid is an
// array: omitempty would never omit it).
func TestPersonEvents_TenantIDIsUUIDOnTheWire(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	require.Equal(t, tid.String(), wireOf(t, integrationevents.PersonPasswordChangedV1{TenantID: tid})["tenant_id"])
	require.Equal(t, tid.String(), wireOf(t, integrationevents.PersonEmailChangedV1{TenantID: tid})["tenant_id"])
	require.NotContains(t, wireOf(t, integrationevents.PersonEmailChangedV1{}), "tenant_id")
}
