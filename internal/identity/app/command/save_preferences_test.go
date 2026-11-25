package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/preference"
	"github.com/leadkart/leadkart-go/internal/identity/domain/preference/preferencetest"
)

func prefRaw() preference.Raw {
	auto := true
	return preference.Raw{Palette: "coral", Mode: "auto", Dock: "side", AutoHideDock: &auto, Density: "compact", Transparency: "off"}
}

func prefNow() time.Time { return time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC) }

func TestSavePreferences_FirstSaveAdds(t *testing.T) {
	t.Parallel()
	repo := preferencetest.NewFakeRepository()
	h := command.NewSavePreferencesHandler(repo, prefNow)
	got, err := h.Handle(t.Context(), command.SavePreferencesCommand{PersonID: "p1", Raw: prefRaw()})
	require.NoError(t, err)
	require.Equal(t, preference.PaletteCoral, got.Palette)
	require.True(t, got.AutoHideDock)
	require.Equal(t, 1, repo.AddCalls)
	require.Equal(t, got, repo.Store["p1"].Values())
}

func TestSavePreferences_SecondSaveReplaces(t *testing.T) {
	t.Parallel()
	repo := preferencetest.NewFakeRepository()
	h := command.NewSavePreferencesHandler(repo, prefNow)
	_, err := h.Handle(t.Context(), command.SavePreferencesCommand{PersonID: "p1", Raw: prefRaw()})
	require.NoError(t, err)
	r := prefRaw()
	r.Palette = "emerald"
	got, err := h.Handle(t.Context(), command.SavePreferencesCommand{PersonID: "p1", Raw: r})
	require.NoError(t, err)
	require.Equal(t, preference.PaletteEmerald, got.Palette)
	require.Equal(t, preference.PaletteEmerald, repo.Store["p1"].Values().Palette)
	require.Equal(t, 1, repo.AddCalls)
	require.Equal(t, 2, repo.UpdateCalls, "each save tries the update first; the first one adds")
}

func TestSavePreferences_LostFirstSaveRaceUpdatesInstead(t *testing.T) {
	t.Parallel()
	repo := preferencetest.NewFakeRepository()
	// another request added the row between our "not found" and our Add
	repo.ForceAddError = preference.ErrAlreadyExists
	other, err := preference.New("p1", preference.Defaults(), prefNow())
	require.NoError(t, err)
	h := command.NewSavePreferencesHandler(&racingRepo{FakeRepository: repo, insertBeforeAdd: other}, prefNow)
	got, err := h.Handle(t.Context(), command.SavePreferencesCommand{PersonID: "p1", Raw: prefRaw()})
	require.NoError(t, err)
	require.Equal(t, preference.PaletteCoral, repo.Store["p1"].Values().Palette)
	require.Equal(t, preference.PaletteCoral, got.Palette)
}

// racingRepo makes Add lose: the winner's row appears just before our Add runs.
type racingRepo struct {
	*preferencetest.FakeRepository
	insertBeforeAdd *preference.Preferences
}

func (r *racingRepo) Add(ctx context.Context, p *preference.Preferences) error {
	r.Store[r.insertBeforeAdd.PersonID()] = r.insertBeforeAdd
	return r.FakeRepository.Add(ctx, p)
}

func TestSavePreferences_InvalidNamesFieldsAndWritesNothing(t *testing.T) {
	t.Parallel()
	repo := preferencetest.NewFakeRepository()
	h := command.NewSavePreferencesHandler(repo, prefNow)
	r := prefRaw()
	r.Mode = "sepia"
	_, err := h.Handle(t.Context(), command.SavePreferencesCommand{PersonID: "p1", Raw: r})
	require.ErrorIs(t, err, preference.ErrInvalid)
	var ve *preference.ValidationError
	require.True(t, errors.As(err, &ve))
	require.Equal(t, map[string][]string{"mode": {"not_in_list"}}, ve.Fields)
	require.Zero(t, repo.AddCalls+repo.UpdateCalls)
}

func TestSavePreferences_RequiresPerson(t *testing.T) {
	t.Parallel()
	_, err := command.NewSavePreferencesHandler(preferencetest.NewFakeRepository(), prefNow).
		Handle(t.Context(), command.SavePreferencesCommand{Raw: prefRaw()})
	require.Error(t, err)
}
