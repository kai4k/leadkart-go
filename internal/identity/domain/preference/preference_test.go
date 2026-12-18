package preference_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/preference"
)

var now = time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)

func valid() preference.Raw {
	auto := true
	return preference.Raw{Palette: "ocean", Mode: "dark", Dock: "side", AutoHideDock: &auto, Density: "compact", Transparency: "reduced", Shortcuts: &auto}
}

func TestDefaults_AreTheWebDefaults(t *testing.T) {
	t.Parallel()
	d := preference.Defaults()
	require.Equal(t, preference.Values{
		Palette: "iris", Mode: "light", Dock: "bottom", AutoHideDock: false, Density: "comfortable", Transparency: "glass", Shortcuts: true,
	}, d)
}

func TestNewValues_AcceptsEveryListedValue(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"iris", "ocean", "coral", "emerald"} {
		for _, m := range []string{"light", "dark", "auto"} {
			for _, tr := range []string{"glass", "reduced", "off"} {
				r := valid()
				r.Palette, r.Mode, r.Transparency = p, m, tr
				v, err := preference.NewValues(r)
				require.NoError(t, err, "%s/%s/%s", p, m, tr)
				require.Equal(t, p, string(v.Palette))
			}
		}
	}
	for _, d := range []string{"bottom", "side"} {
		for _, dn := range []string{"comfortable", "compact"} {
			r := valid()
			r.Dock, r.Density = d, dn
			_, err := preference.NewValues(r)
			require.NoError(t, err)
		}
	}
}

func TestNewValues_RefusesUnknownAndMissingNamingEachField(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mut    func(*preference.Raw)
		fields map[string][]string
	}{
		{"unknown palette", func(r *preference.Raw) { r.Palette = "magenta" }, map[string][]string{"palette": {"not_in_list"}}},
		{"unknown mode", func(r *preference.Raw) { r.Mode = "Dark" }, map[string][]string{"mode": {"not_in_list"}}},
		{"unknown dock", func(r *preference.Raw) { r.Dock = "top" }, map[string][]string{"dock": {"not_in_list"}}},
		{"unknown density", func(r *preference.Raw) { r.Density = "tight" }, map[string][]string{"density": {"not_in_list"}}},
		{"unknown transparency", func(r *preference.Raw) { r.Transparency = "frosted" }, map[string][]string{"transparency": {"not_in_list"}}},
		{"missing palette", func(r *preference.Raw) { r.Palette = "" }, map[string][]string{"palette": {"required"}}},
		{"missing auto_hide_dock", func(r *preference.Raw) { r.AutoHideDock = nil }, map[string][]string{"auto_hide_dock": {"required"}}},
		{"missing shortcuts", func(r *preference.Raw) { r.Shortcuts = nil }, map[string][]string{"shortcuts": {"required"}}},
		{"two at once", func(r *preference.Raw) { r.Mode = "x"; r.Dock = "y" }, map[string][]string{"mode": {"not_in_list"}, "dock": {"not_in_list"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := valid()
			tc.mut(&r)
			_, err := preference.NewValues(r)
			require.ErrorIs(t, err, preference.ErrInvalid)
			var ve *preference.ValidationError
			require.ErrorAs(t, err, &ve)
			require.Equal(t, tc.fields, ve.Fields)
		})
	}
}

func TestPreferences_NewAndReplace(t *testing.T) {
	t.Parallel()
	v, err := preference.NewValues(valid())
	require.NoError(t, err)
	p, err := preference.New("person-1", v, now)
	require.NoError(t, err)
	require.Equal(t, preference.PersonID("person-1"), p.PersonID())
	require.Equal(t, v, p.Values())
	require.Equal(t, now, p.UpdatedAt())

	later := now.Add(time.Hour)
	p.Replace(preference.Defaults(), later)
	require.Equal(t, preference.Defaults(), p.Values())
	require.Equal(t, later, p.UpdatedAt())
}

func TestPreferences_NewRequiresPerson(t *testing.T) {
	t.Parallel()
	_, err := preference.New("", preference.Defaults(), now)
	require.Error(t, err)
}
