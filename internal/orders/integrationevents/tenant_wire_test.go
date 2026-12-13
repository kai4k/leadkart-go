package integrationevents_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// TenantID is a uuid.UUID like every other module's (ADR 0082); on the wire it is the canonical string.
func TestTenantScopedEvents_TenantIDIsUUIDOnTheWire(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	ev := integrationevents.OrderPackedV1{TenantIDClaim: tid}
	require.Equal(t, tid, ev.TenantID())
	raw, err := json.Marshal(ev)
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(raw, &m))
	require.Equal(t, tid.String(), m["tenant_id"])
	var back integrationevents.OrderPackedV1
	require.NoError(t, json.Unmarshal(raw, &back))
	require.Equal(t, tid, back.TenantID())
}
