//go:build integration

// arch-test:no-timeout-needed — per-test clone database; each case is a few short statements.
//
// SQL-CONTRACT COVERAGE: one row per person (PK), add-then-update round trip, a lost first-save
// race surfaces as ErrAlreadyExists, the CHECK constraints refuse a value outside the lists, and a
// person's row is invisible to another person's read.

package adapters_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/preference"
)

func seedPersonID(t *testing.T) preference.PersonID {
	t.Helper()
	pool := repoFixture(t)
	p := newPerson(t, ids.NewV7().String()+"@pref.test")
	require.NoError(t, adapters.NewPersonRepository(pool, pg.NewTransactor(pool)).Add(t.Context(), p))
	return preference.PersonID(p.ID().String())
}

// TestPreferenceStorePG shares one database between its cases, which run one at a time and seed what they read.
func TestPreferenceStorePG(t *testing.T) {
	t.Parallel()
	repoFixture(t)                                      // holds the database from the first case to the last
	t.Run("AddGetUpdateRoundTrip", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		repo := adapters.NewPreferenceRepository(pool, pg.NewTransactor(pool))
		pid := seedPersonID(t)

		_, err := repo.GetByPersonID(t.Context(), pid)
		require.ErrorIs(t, err, preference.ErrNotFound)

		v := preference.Values{Palette: "coral", Mode: "auto", Dock: "side", AutoHideDock: true, Density: "compact", Transparency: "off"}
		at := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
		p, err := preference.New(pid, v, at)
		require.NoError(t, err)
		require.NoError(t, repo.Add(t.Context(), p))

		got, err := repo.GetByPersonID(t.Context(), pid)
		require.NoError(t, err)
		require.Equal(t, v, got.Values())
		require.True(t, got.UpdatedAt().Equal(at))

		v2 := preference.Defaults()
		later := at.Add(time.Hour)
		require.NoError(t, repo.UpdateByID(t.Context(), pid, func(p *preference.Preferences) (bool, error) {
			p.Replace(v2, later)
			return true, nil
		}))
		got, err = repo.GetByPersonID(t.Context(), pid)
		require.NoError(t, err)
		require.Equal(t, v2, got.Values())
		require.True(t, got.UpdatedAt().Equal(later))
	})
	t.Run("UpdateNoOpAndMissing", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		repo := adapters.NewPreferenceRepository(pool, pg.NewTransactor(pool))
		pid := seedPersonID(t)
		require.ErrorIs(t, repo.UpdateByID(t.Context(), pid, func(*preference.Preferences) (bool, error) { return true, nil }), preference.ErrNotFound)

		p, _ := preference.New(pid, preference.Defaults(), time.Now())
		require.NoError(t, repo.Add(t.Context(), p))
		boom := errors.New("boom")
		require.ErrorIs(t, repo.UpdateByID(t.Context(), pid, func(p *preference.Preferences) (bool, error) {
			p.Replace(preference.Values{Palette: "ocean", Mode: "dark", Dock: "side", Density: "compact", Transparency: "off"}, time.Now())
			return true, boom
		}), boom)
		require.NoError(t, repo.UpdateByID(t.Context(), pid, func(p *preference.Preferences) (bool, error) {
			p.Replace(preference.Values{Palette: "ocean", Mode: "dark", Dock: "side", Density: "compact", Transparency: "off"}, time.Now())
			return false, nil
		}))
		got, err := repo.GetByPersonID(t.Context(), pid)
		require.NoError(t, err)
		require.Equal(t, preference.Defaults(), got.Values(), "a rolled-back or no-op update stores nothing")
	})
	t.Run("SecondAddIsAlreadyExists", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		repo := adapters.NewPreferenceRepository(pool, pg.NewTransactor(pool))
		pid := seedPersonID(t)
		p, _ := preference.New(pid, preference.Defaults(), time.Now())
		require.NoError(t, repo.Add(t.Context(), p))
		require.ErrorIs(t, repo.Add(t.Context(), p), preference.ErrAlreadyExists)
	})
	t.Run("RowsArePerPerson", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		repo := adapters.NewPreferenceRepository(pool, pg.NewTransactor(pool))
		a, b := seedPersonID(t), seedPersonID(t)
		v := preference.Defaults()
		v.Palette = preference.PaletteEmerald
		pa, _ := preference.New(a, v, time.Now())
		require.NoError(t, repo.Add(t.Context(), pa))
		_, err := repo.GetByPersonID(t.Context(), b)
		require.ErrorIs(t, err, preference.ErrNotFound)
	})
	t.Run("CheckConstraintsRefuseUnlistedValues", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		for _, col := range []string{"palette", "mode", "dock", "density", "transparency"} {
			pid := seedPersonID(t)
			vals := map[string]string{"palette": "iris", "mode": "light", "dock": "bottom", "density": "comfortable", "transparency": "glass"}
			vals[col] = "bogus"
			err := db.New(pool).InsertPersonPreferences(t.Context(), db.InsertPersonPreferencesParams{
				PersonID: pgconv.PgUUID(uuid.MustParse(string(pid))), Palette: vals["palette"], Mode: vals["mode"], Dock: vals["dock"],
				Density: vals["density"], Transparency: vals["transparency"], UpdatedAt: pgconv.PgRequiredTimestamp(time.Now()),
			})
			require.Error(t, err, col)
		}
	})
}
