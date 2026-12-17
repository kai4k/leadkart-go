//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts + package-level
//   `task ci:test:int -timeout=15m` bound execution.

package adapters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// stallNow is the clock of the stall test: years before any other test's notes, so a count across every
// company (the gauge runs as the platform) sees no other test's notes; an earlier run's stay, so the test counts its own.
var stallNow = time.Date(2001, 3, 1, 12, 0, 0, 0, time.UTC)

// A note dispatching for 6 minutes is stalled; 4 minutes is not yet; a dispatched one never is, however old.
func TestSagaStallPG_CountsOnlyPendingPastTheCutoff(t *testing.T) {
	pool := dispatchPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewConsignmentNoteRepository(pool, tx)
	tenantID, actor := tenant.ID(ids.NewV7().String()), membership.ID(ids.NewV7().String())
	note := func(requestedAt time.Time, answered bool) {
		t.Helper()
		cn := newNote(t, tenantID, consignmentnote.OrderID(ids.NewV7().String()))
		require.NoError(t, repo.Add(t.Context(), cn))
		attempt := ids.NewV7().String()
		require.NoError(t, repo.UpdateByID(t.Context(), tenantID, cn.ID(), func(c *consignmentnote.ConsignmentNote) (bool, error) {
			if err := c.RequestDispatch(attempt, "BD-"+attempt[:8], actor, requestedAt); err != nil {
				return false, err
			}
			if answered { // Orders answered: the note is dispatched
				require.True(t, c.CompleteDispatch(attempt, requestedAt.Add(time.Second)))
			}
			return true, nil
		}))
	}
	stall, cutoff := adapters.NewSagaStallPG(pool, tx), stallNow.Add(-messaging.SagaStallAfter)
	count := func() int64 {
		t.Helper()
		n, err := stall.CountStalledDispatches(t.Context(), cutoff)
		require.NoError(t, err)
		return n
	}
	// the gauge counts across every company: what another run (or -count=2) left stays, so the test measures
	// what its own notes add
	before := count()
	note(stallNow.Add(-6*time.Minute), false)
	note(stallNow.Add(-4*time.Minute), false)
	note(stallNow.Add(-time.Hour), true)

	require.Equal(t, int64(1), count()-before, "the note dispatching for 6 minutes only")
}
