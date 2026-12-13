package integrationevents_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/platform/domain/leadcredit"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// TenantID is a uuid.UUID like every other module's (ADR 0082); on the wire it stays the canonical string.
func TestTenantScopedEvents_TenantIDIsUUIDOnTheWire(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	for name, ev := range map[string]integrationevents.TenantScoped{
		"lead_purchased":       integrationevents.LeadPurchasedV1{TenantIDClaim: tid},
		"lead_credit_adjusted": integrationevents.LeadCreditAdjustedV1{TenantIDClaim: tid},
	} {
		require.Equal(t, tid, ev.TenantID(), name)
		raw, err := json.Marshal(ev)
		require.NoError(t, err, name)
		var m map[string]any
		require.NoError(t, json.Unmarshal(raw, &m), name)
		require.Equal(t, tid.String(), m["tenant_id"], name)
	}
}

func TestFromDomainEvent_LeadCreditCarriesTheTenantAsUUID(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	got, err := integrationevents.FromDomainEvent(leadcredit.AdjustedEvent{TenantID: leadcredit.TenantID(tid.String())})
	require.NoError(t, err)
	require.Equal(t, tid, got.(integrationevents.LeadCreditAdjustedV1).TenantID())

	_, err = integrationevents.FromDomainEvent(leadcredit.AdjustedEvent{TenantID: "not-a-uuid"})
	require.ErrorIs(t, err, integrationevents.ErrInvalidTenant)
}
