package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/preference"
	"github.com/leadkart/leadkart-go/internal/identity/domain/preference/preferencetest"
)

func prefRaw() preference.Raw {
	auto := true
	return preference.Raw{Palette: "coral", Mode: "auto", Dock: "side", AutoHideDock: &auto, Density: "compact", Transparency: "off", Shortcuts: &auto}
}

func prefNow() time.Time { return time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC) }

func TestSavePreferences_FirstSaveAdds(t *testing.T) {
	t.Parallel()
	repo := preferencetest.NewFakeRepository()
	h := command.NewSavePreferencesHandler(repo, prefNow)
	require.NoError(t, h.Handle(t.Context(), command.SavePreferencesCommand{PersonID: "p1", Raw: prefRaw()}))
	got := repo.Store["p1"].Values()
	require.Equal(t, preference.PaletteCoral, got.Palette)
	require.True(t, got.AutoHideDock)
	require.Equal(t, 1, repo.AddCalls)
	require.Equal(t, prefNow(), repo.Store["p1"].UpdatedAt())
}

func TestSavePreferences_SecondSaveReplaces(t *testing.T) {
	t.Parallel()
	repo := preferencetest.NewFakeRepository()
	h := command.NewSavePreferencesHandler(repo, prefNow)
	require.NoError(t, h.Handle(t.Context(), command.SavePreferencesCommand{PersonID: "p1", Raw: prefRaw()}))
	r := prefRaw()
	r.Palette = "emerald"
	require.NoError(t, h.Handle(t.Context(), command.SavePreferencesCommand{PersonID: "p1", Raw: r}))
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
	require.NoError(t, h.Handle(t.Context(), command.SavePreferencesCommand{PersonID: "p1", Raw: prefRaw()}))
	require.Equal(t, preference.PaletteCoral, repo.Store["p1"].Values().Palette)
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
	err := h.Handle(t.Context(), command.SavePreferencesCommand{PersonID: "p1", Raw: r})
	require.ErrorIs(t, err, preference.ErrInvalid)
	var ve *preference.ValidationError
	require.ErrorAs(t, err, &ve)
	require.Equal(t, map[string][]string{"mode": {"not_in_list"}}, ve.Fields)
	require.Zero(t, repo.AddCalls+repo.UpdateCalls)
}

func TestSavePreferences_RequiresPerson(t *testing.T) {
	t.Parallel()
	err := command.NewSavePreferencesHandler(preferencetest.NewFakeRepository(), prefNow).
		Handle(t.Context(), command.SavePreferencesCommand{Raw: prefRaw()})
	require.Error(t, err)
}

func TestSavePreferences_ShortcutsOffIsStoredNotDefaulted(t *testing.T) {
	t.Parallel()
	repo := preferencetest.NewFakeRepository()
	h := command.NewSavePreferencesHandler(repo, prefNow)
	r := prefRaw()
	off := false
	r.Shortcuts = &off
	require.NoError(t, h.Handle(t.Context(), command.SavePreferencesCommand{PersonID: "p1", Raw: r}))
	require.False(t, repo.Store["p1"].Values().Shortcuts)
}
