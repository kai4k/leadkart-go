package material_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
)

func TestMaterial_MutatorsRecordTheirFact(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(*material.Material) error
		want   func(*material.Material) material.Event
	}{
		{"update", func(m *material.Material) error {
			return m.Update(material.Details{Name: "Carton 10s", Unit: "nos"}, now)
		}, func(m *material.Material) material.Event {
			return material.Updated{MaterialID: m.ID(), TenantID: m.TenantID(), At: now}
		}},
		{"deactivate", func(m *material.Material) error { return m.Deactivate(now) }, func(m *material.Material) material.Event {
			return material.Deactivated{MaterialID: m.ID(), TenantID: m.TenantID(), At: now}
		}},
		{"reactivate", func(m *material.Material) error {
			if err := m.Deactivate(now); err != nil {
				return err
			}
			m.PullEvents()
			return m.Reactivate(now)
		}, func(m *material.Material) material.Event {
			return material.Reactivated{MaterialID: m.ID(), TenantID: m.TenantID(), At: now}
		}},
		{"stock moved", func(m *material.Material) error {
			return m.Apply(material.MovementReceipt, 10, "GRN-1", actor, "mv1", now)
		}, func(m *material.Material) material.Event {
			return material.StockMoved{MaterialID: m.ID(), TenantID: m.TenantID(), At: now}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := carton(t)
			m.PullEvents()
			require.NoError(t, tc.mutate(m))
			evs := m.PullEvents()
			require.Len(t, evs, 1)
			require.Equal(t, tc.want(m), evs[0])
		})
	}
}

func TestMaterial_NewRecordsRegistered(t *testing.T) {
	t.Parallel()
	m := carton(t)
	require.Equal(t, material.Registered{MaterialID: m.ID(), TenantID: m.TenantID(), At: now}, m.PullEvents()[0])
}
