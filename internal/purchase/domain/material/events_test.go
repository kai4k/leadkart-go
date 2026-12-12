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
		want   material.Event
	}{
		{"update", func(m *material.Material) error {
			return m.Update(material.Details{Name: "Carton 10s", Unit: "nos"}, now)
		}, material.Updated{}},
		{"deactivate", func(m *material.Material) error { return m.Deactivate(now) }, material.Deactivated{}},
		{"reactivate", func(m *material.Material) error {
			if err := m.Deactivate(now); err != nil {
				return err
			}
			m.PullEvents()
			return m.Reactivate(now)
		}, material.Reactivated{}},
		{"stock moved", func(m *material.Material) error {
			return m.Apply(material.MovementReceipt, 10, "GRN-1", actor, "mv1", now)
		}, material.StockMoved{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := carton(t)
			m.PullEvents()
			require.NoError(t, tc.mutate(m))
			evs := m.PullEvents()
			require.Len(t, evs, 1)
			require.IsType(t, tc.want, evs[0])
		})
	}
}

func TestMaterial_NewRecordsRegistered(t *testing.T) {
	t.Parallel()
	m := carton(t)
	require.IsType(t, material.Registered{}, m.PullEvents()[0])
}
