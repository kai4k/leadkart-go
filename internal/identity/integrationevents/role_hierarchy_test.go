package integrationevents_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// A uuid.UUID is an array, so omitempty never omits it; the actor is absent from the wire only via omitzero.
func TestRoleHierarchyEvents_ZeroActorIsAbsentFromTheWire(t *testing.T) {
	t.Parallel()
	actor := uuid.New()
	for name, tc := range map[string]struct {
		key string
		ev  func(by uuid.UUID) any
	}{
		"established": {"established_by_membership_id", func(by uuid.UUID) any {
			return integrationevents.RoleHierarchyEdgeEstablishedV1{EstablishedByMembershipID: by}
		}},
		"removed": {"removed_by_membership_id", func(by uuid.UUID) any {
			return integrationevents.RoleHierarchyEdgeRemovedV1{RemovedByMembershipID: by}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wire := func(by uuid.UUID) map[string]any {
				raw, err := json.Marshal(tc.ev(by))
				require.NoError(t, err)
				var m map[string]any
				require.NoError(t, json.Unmarshal(raw, &m))
				return m
			}
			require.NotContains(t, wire(uuid.Nil), tc.key)
			require.Equal(t, actor.String(), wire(actor)[tc.key])
		})
	}
}
