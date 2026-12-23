package integrationevents_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// TenantID is a uuid.UUID like every other module's (ADR 0082); on the wire it is the canonical string.
// Every tenant-scoped event in the catalogue honours that, not just one.
func TestTenantScopedEvents_TenantIDIsUUIDOnTheWire(t *testing.T) {
	t.Parallel()
	seen := 0
	for _, e := range integrationevents.Catalogue() {
		if _, ok := e.(integrationevents.TenantScoped); !ok {
			continue
		}
		typ := reflect.TypeOf(e)
		t.Run(typ.Name(), func(t *testing.T) {
			t.Parallel()
			tid := uuid.New()
			v := reflect.New(typ).Elem()
			set := false
			for i := range typ.NumField() {
				if strings.Split(typ.Field(i).Tag.Get("json"), ",")[0] == "tenant_id" {
					v.Field(i).Set(reflect.ValueOf(tid))
					set = true
				}
			}
			require.True(t, set, "no tenant_id field of type uuid.UUID")
			require.Equal(t, tid, v.Interface().(integrationevents.TenantScoped).TenantID())
			raw, err := json.Marshal(v.Interface())
			require.NoError(t, err)
			var m map[string]any
			require.NoError(t, json.Unmarshal(raw, &m))
			require.Equal(t, tid.String(), m["tenant_id"])
			back := reflect.New(typ)
			require.NoError(t, json.Unmarshal(raw, back.Interface()))
			require.Equal(t, tid, back.Elem().Interface().(integrationevents.TenantScoped).TenantID())
		})
		seen++
	}
	require.Positive(t, seen)
}
