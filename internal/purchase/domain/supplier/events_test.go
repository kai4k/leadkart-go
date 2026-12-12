package supplier_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// One event per fact: every mutator records exactly its own event type.
func TestSupplier_MutatorsRecordTheirFact(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(*supplier.Supplier) error
		want   supplier.Event
	}{
		{"update", func(s *supplier.Supplier) error { return s.Update(manufacturer(), now) }, supplier.Updated{}},
		{"deactivate", func(s *supplier.Supplier) error { return s.Deactivate(now) }, supplier.Deactivated{}},
		{"reactivate", func(s *supplier.Supplier) error {
			if err := s.Deactivate(now); err != nil {
				return err
			}
			s.PullEvents()
			return s.Reactivate(now)
		}, supplier.Reactivated{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, err := supplier.New(input(manufacturer()))
			require.NoError(t, err)
			s.PullEvents()
			require.NoError(t, tc.mutate(s))
			evs := s.PullEvents()
			require.Len(t, evs, 1)
			require.IsType(t, tc.want, evs[0])
		})
	}
}

func TestSupplier_DeactivateRecordsDeactivated(t *testing.T) {
	t.Parallel()
	s, err := supplier.New(input(manufacturer()))
	require.NoError(t, err)
	s.PullEvents()
	require.NoError(t, s.Deactivate(now))
	require.Equal(t, []supplier.Event{supplier.Deactivated{SupplierID: s.ID(), TenantID: s.TenantID(), At: now}}, s.PullEvents())
}

func TestNew_RecordsRegisteredManual(t *testing.T) {
	t.Parallel()
	s, err := supplier.New(input(manufacturer()))
	require.NoError(t, err)
	require.Equal(t, []supplier.Event{supplier.Registered{SupplierID: s.ID(), TenantID: s.TenantID(),
		Source: supplier.SourceManual, Kind: supplier.KindManufacturer, At: now}}, s.PullEvents())
}
