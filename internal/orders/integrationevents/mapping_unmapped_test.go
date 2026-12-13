package integrationevents_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// strayEvent is no Orders domain event, but it has a Tenant() like a cheque event does.
type strayEvent struct{ tid tenant.ID }

func (e strayEvent) Tenant() tenant.ID { return e.tid }

// An unmapped type is the programmer error the mapping panics on, whatever its tenant looks like: a
// malformed tenant on a type the mapping does not know must never turn into a tenant-parse error.
func TestFromDomainEvent_UnmappedTypeStillPanicsWhateverItsTenant(t *testing.T) {
	t.Parallel()
	require.PanicsWithValue(t, "orders integrationevents: unmapped domain event integrationevents_test.strayEvent", func() {
		_, _ = integrationevents.FromDomainEvent(strayEvent{tid: "not-a-uuid"})
	})
}
