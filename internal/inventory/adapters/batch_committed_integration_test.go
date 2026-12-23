//go:build integration

// arch-test:no-timeout-needed — the shared repo fixture bounds the start of Postgres.

package adapters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// committed_at is written once: neither save path clears or moves a stored value, whatever the
// aggregate it is handed says.
func TestBatchRepository_CommittedAtIsNeverOverwritten(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	later := fixedNow.Add(48 * time.Hour)
	reserve := func(at time.Time) func(*batch.Batch) (bool, error) {
		return func(b *batch.Batch) (bool, error) {
			return true, b.ApplyMovement(batch.MovementReservation, 1, at, at)
		}
	}
	paths := map[string]func(batch.ID, func(*batch.Batch) (bool, error)) error{
		"one": func(id batch.ID, fn func(*batch.Batch) (bool, error)) error {
			return rig.batches.UpdateByID(rig.ctx, rig.tid, id, fn)
		},
		"many": func(id batch.ID, fn func(*batch.Batch) (bool, error)) error {
			return rig.batches.UpdateByIDs(rig.ctx, rig.tid, []batch.ID{id}, fn)
		},
	}
	for name, save := range paths {
		b := rig.importedBatch(t, pid, fullBatchSpec(), 10)
		committed := func() time.Time {
			t.Helper()
			got, err := rig.batches.GetByID(rig.ctx, rig.tid, b.ID())
			require.NoError(t, err)
			return got.CommittedAt()
		}
		uncommitted, err := rig.batches.GetByID(rig.ctx, rig.tid, b.ID())
		require.NoError(t, err)
		require.True(t, uncommitted.CommittedAt().IsZero(), name)

		require.NoError(t, save(b.ID(), reserve(fixedNow)), name)
		require.True(t, committed().Equal(fixedNow), "%s: the first commit is saved, got %s", name, committed())

		overwrite := func(with func() batch.Batch) {
			t.Helper()
			require.NoError(t, save(b.ID(), func(cur *batch.Batch) (bool, error) {
				*cur = with()
				return true, nil
			}), name)
		}
		overwrite(func() batch.Batch { return *uncommitted })
		require.True(t, committed().Equal(fixedNow), "%s: an uncommitted aggregate cleared it, got %s", name, committed())

		moved := *uncommitted
		require.NoError(t, moved.ApplyMovement(batch.MovementReservation, 1, later, later))
		overwrite(func() batch.Batch { return moved })
		require.True(t, committed().Equal(fixedNow), "%s: a later commit moved it, got %s", name, committed())
	}
}
