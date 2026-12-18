package query_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/preference"
	"github.com/leadkart/leadkart-go/internal/identity/domain/preference/preferencetest"
)

var at = time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)

// viewOf is the expected read model of validated values (UpdatedAt unset).
func viewOf(v preference.Values) query.PreferencesView {
	return query.PreferencesView{
		Palette: string(v.Palette), Mode: string(v.Mode), Dock: string(v.Dock),
		AutoHideDock: v.AutoHideDock, Density: string(v.Density), Transparency: string(v.Transparency), Shortcuts: v.Shortcuts,
	}
}

func TestGetPreferences_NothingStoredReturnsDefaults(t *testing.T) {
	t.Parallel()
	h := query.NewGetPreferencesHandler(preferencetest.NewFakeRepository())
	got, err := h.Handle(t.Context(), query.GetPreferencesQuery{PersonID: "p1"})
	require.NoError(t, err)
	require.Equal(t, viewOf(preference.Defaults()), got)
}

func TestGetPreferences_ReturnsStored(t *testing.T) {
	t.Parallel()
	repo := preferencetest.NewFakeRepository()
	v := preference.Defaults()
	v.Palette = preference.PaletteOcean
	p, err := preference.New("p1", v, at)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), p))
	got, err := query.NewGetPreferencesHandler(repo).Handle(t.Context(), query.GetPreferencesQuery{PersonID: "p1"})
	require.NoError(t, err)
	want := viewOf(v)
	want.UpdatedAt = &at
	require.Equal(t, want, got, "a saved look carries when it was saved")
}

// Nothing saved yet is the one state the web must tell from a saved look: UpdatedAt is nil.
func TestGetPreferences_NeverSavedHasNoUpdatedAt(t *testing.T) {
	t.Parallel()
	got, err := query.NewGetPreferencesHandler(preferencetest.NewFakeRepository()).
		Handle(t.Context(), query.GetPreferencesQuery{PersonID: "p1"})
	require.NoError(t, err)
	require.Nil(t, got.UpdatedAt)
}

func TestGetPreferences_OnlyOwnPersonsRow(t *testing.T) {
	t.Parallel()
	repo := preferencetest.NewFakeRepository()
	v := preference.Defaults()
	v.Palette = preference.PaletteCoral
	p, _ := preference.New("p1", v, at)
	require.NoError(t, repo.Add(t.Context(), p))
	got, err := query.NewGetPreferencesHandler(repo).Handle(t.Context(), query.GetPreferencesQuery{PersonID: "p2"})
	require.NoError(t, err)
	require.Equal(t, viewOf(preference.Defaults()), got)
}

func TestGetPreferences_RepositoryErrorPropagates(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	h := query.NewGetPreferencesHandler(errPrefRepo{err: boom})
	_, err := h.Handle(t.Context(), query.GetPreferencesQuery{PersonID: "p1"})
	require.ErrorIs(t, err, boom)
}

func TestGetPreferences_RequiresPerson(t *testing.T) {
	t.Parallel()
	_, err := query.NewGetPreferencesHandler(preferencetest.NewFakeRepository()).Handle(t.Context(), query.GetPreferencesQuery{})
	require.Error(t, err)
}

// errPrefRepo fails every read.
type errPrefRepo struct {
	preference.Repository
	err error
}

func (r errPrefRepo) GetByPersonID(context.Context, preference.PersonID) (*preference.Preferences, error) {
	return nil, r.err
}
