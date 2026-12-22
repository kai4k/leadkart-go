//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Imported calls land in one statement under their source keys, read back with who and when; a key taken
// again is ErrSourceKeyTaken and writes nothing; ListIDsBySourceKeys names what a key holds.
func TestCallLogRepository_ImportedCallsKeepTheirKeyAndRefuseARepeat(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	tx := pg.NewTransactor(pool)
	leads, calls := adapters.NewCrmLeadRepository(pool, tx), adapters.NewCallLogRepository(pool, tx)
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	member, importID := ids.NewV7().String(), uuid.New()
	lead := importedCustomer(t, tid, crmlead.Profile{ContactName: "Asha Pharma", Pincode: "302001"}, importID.String(), member, uuid.Nil)
	require.NoError(t, leads.Add(ctx, lead))

	at := time.Date(2026, 11, 3, 4, 30, 0, 0, time.UTC)
	mk := func(key, by, name string) *calllog.CallLog {
		c, err := calllog.NewImported(calllog.ID(ids.NewV7().String()), tid, lead.ID(), calllog.OutcomeConnected, "spoke", by, name,
			importID.String(), key, at, importedAt)
		require.NoError(t, err)
		return c
	}
	a, b := mk("F1", member, ""), mk("F2", member, "Ghost Rep")
	require.NoError(t, calls.AddMany(ctx, tid, []*calllog.CallLog{a, b}))

	got, err := calls.GetByID(ctx, tid, a.ID())
	require.NoError(t, err)
	require.Equal(t, "F1", got.SourceKey())
	require.True(t, got.LoggedAt().Equal(at))
	gotB, err := calls.GetByID(ctx, tid, b.ID())
	require.NoError(t, err)
	require.Equal(t, "Ghost Rep", gotB.ByName())

	keyed, err := calls.ListIDsBySourceKeys(ctx, tid, []string{"F1", "F2", "NOPE"})
	require.NoError(t, err)
	require.Len(t, keyed, 2)
	require.Equal(t, a.ID(), keyed["F1"].ID)
	require.Equal(t, importID, keyed["F1"].ImportID)

	err = calls.AddMany(ctx, tid, []*calllog.CallLog{mk("F3", member, ""), mk("F1", member, "")})
	require.ErrorIs(t, err, calllog.ErrSourceKeyTaken)
	again, err := calls.ListIDsBySourceKeys(ctx, tid, []string{"F3"})
	require.NoError(t, err)
	require.Empty(t, again, "a refused batch writes nothing")
}
