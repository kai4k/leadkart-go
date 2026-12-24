//go:build integration

// arch-test:no-timeout-needed — a handful of single-statement queries on t.Context().

package adapters_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
)

// The platform-access trail: only the two scope actions, newest first, each filter on its own.
// SQL-contract: the trail query's action set, optional filters and newest-first order.
func TestAuditReaderPG_ListPlatformAccessFilters(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	reader := adapters.NewAuditReaderPG(pool, pg.NewTransactor(pool))
	op, otherOp, tn, otherTn := ids.NewV7(), ids.NewV7(), ids.NewV7(), ids.NewV7()
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	insert := func(action string, person, tenant uuid.UUID, at time.Time) uuid.UUID {
		t.Helper()
		id := ids.NewV7()
		require.NoError(t, audit.NewWriter(pool, slog.Default(), time.Now).WriteStrictMany(t.Context(), []audit.Entry{{
			ID: id, Action: action, UserID: person, TenantID: tenant, OccurredAtUTC: at,
			Duration: time.Millisecond, Succeeded: true, Payload: []byte("{}"),
		}}))
		return id
	}
	read := insert(audit.ActionPlatformScopeRead, op, tn, t0)
	write := insert(audit.ActionPlatformScopeWrite, op, otherTn, t0.Add(time.Hour))
	other := insert(audit.ActionPlatformScopeRead, otherOp, tn, t0.Add(2*time.Hour))
	insert("crm.lead.assigned.v1", op, tn, t0)

	list := func(f audit.AccessFilter) []uuid.UUID {
		t.Helper()
		rows, err := reader.ListPlatformAccess(t.Context(), f, t0.Add(24*time.Hour), uuid.Max, 100)
		require.NoError(t, err)
		out := make([]uuid.UUID, 0, len(rows))
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return out
	}

	require.Equal(t, []uuid.UUID{other, write, read}, list(audit.AccessFilter{}))
	require.Equal(t, []uuid.UUID{write, read}, list(audit.AccessFilter{OperatorID: op}))
	require.Equal(t, []uuid.UUID{other, read}, list(audit.AccessFilter{TenantID: tn}))
	require.Equal(t, []uuid.UUID{write}, list(audit.AccessFilter{From: t0.Add(time.Hour), To: t0.Add(2 * time.Hour)}), "from is inclusive, to exclusive")
}
