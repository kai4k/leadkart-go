//go:build integration

// arch-test:no-timeout-needed — per-test clone database; a few single-row statements.
// arch-test:sql-contract — the member layout statements (member_layouts.sql), on real Postgres under RLS.

package adapters_test

import (
	"fmt"
	"os"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/adapters"
	"github.com/leadkart/leadkart-go/internal/home/domain/memberlayout"
)

var sharedPG *pgtest.Container //nolint:gochecknoglobals // canonical TestMain shared-fixture pattern

func TestMain(m *testing.M) {
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) { sharedPG = c })
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil {
		fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

// SQL-contract: one layout per member, kind and company; a stale version conflicts; RLS hides it elsewhere.
func TestLayoutRepository_StoresOneLayoutPerMemberAndCompany(t *testing.T) {
	t.Parallel()
	repo := adapters.NewLayoutRepository(pg.NewTransactor(sharedPG.Pool(t)))
	tid, other := tenancy.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String())
	me := ids.NewV7().String()
	ctx := tenancy.WithID(t.Context(), tid)
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)

	empty, err := repo.GetByKeys(ctx, tid, me, "owner")
	require.NoError(t, err)
	require.Zero(t, empty.Version())
	require.True(t, empty.Layout().Reset)

	save := func(version int64, lane string) error {
		return repo.UpdateByID(ctx, tid, me, "owner", func(m *memberlayout.MemberLayout) error {
			return m.Replace(memberlayout.Layout{Lanes: [][]string{{lane}}}, version, now)
		})
	}
	require.NoError(t, save(0, "pipeline"))
	require.NoError(t, save(1, "today"))
	require.ErrorIs(t, save(1, "campus"), memberlayout.ErrVersionConflict)

	got, err := repo.GetByKeys(ctx, tid, me, "owner")
	require.NoError(t, err)
	require.EqualValues(t, 2, got.Version())
	require.Equal(t, [][]string{{"today"}}, got.Layout().Lanes)

	hidden, err := repo.GetByKeys(tenancy.WithID(t.Context(), other), other, me, "owner")
	require.NoError(t, err)
	require.Zero(t, hidden.Version(), "another company reads nothing")
}
