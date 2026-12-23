//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// End-to-end HTTP contract of the per-person look preferences (G1c):
// GET and PUT /api/v1/auth/me/preferences. One row per person across companies; GET with nothing
// stored answers the defaults; PUT replaces the whole look and answers the stored resource (ADR
// 0038); an unlisted value is a 422 with per-field errors.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

const prefsPath = "/api/v1/auth/me/preferences"

func prefsBody(palette, mode, dock string, autoHide bool, density, transparency string, shortcuts bool) map[string]any {
	return map[string]any{
		"palette": palette, "mode": mode, "dock": dock, "auto_hide_dock": autoHide,
		"density": density, "transparency": transparency, "shortcuts": shortcuts,
	}
}

func getPrefs(t *testing.T, f hosttest.HTTPFixture, tok string) ports.PreferencesDto {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, prefsPath, tok, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("GET preferences: %d %s", r.Status, r.Body)
	}
	var out ports.PreferencesDto
	if err := json.Unmarshal(r.Body, &out); err != nil {
		t.Fatalf("decode: %v %s", err, r.Body)
	}
	return out
}

func TestHTTP_Preferences_DefaultsThenSaveThenReplace(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "prefs")
	tok := owner.AccessToken

	want := ports.PreferencesRequest{Palette: "iris", Mode: "light", Dock: "bottom", AutoHideDock: false, Density: "comfortable", Transparency: "glass", Shortcuts: true}
	first := getPrefs(t, f, tok) // always 200, even with nothing saved
	if first.PreferencesRequest != want {
		t.Fatalf("defaults = %+v, want %+v", first.PreferencesRequest, want)
	}
	if first.UpdatedAt != nil {
		t.Fatalf("never saved: updated_at = %v, want null", first.UpdatedAt)
	}
	if raw := hosttest.JsonObject(t, f.AuthedJSON(t, http.MethodGet, prefsPath, tok, nil)); raw["updated_at"] != nil || len(raw) != 8 {
		t.Fatalf("never saved: body keys %v, want updated_at present and null", raw)
	}

	r := f.AuthedJSON(t, http.MethodPut, prefsPath, tok, prefsBody("ocean", "dark", "side", true, "compact", "reduced", false))
	if r.Status != http.StatusOK {
		t.Fatalf("PUT: %d %s", r.Status, r.Body)
	}
	var put ports.PreferencesDto
	if err := json.Unmarshal(r.Body, &put); err != nil {
		t.Fatalf("decode: %v", err)
	}
	saved := ports.PreferencesRequest{Palette: "ocean", Mode: "dark", Dock: "side", AutoHideDock: true, Density: "compact", Transparency: "reduced", Shortcuts: false}
	if put.PreferencesRequest != saved || put.UpdatedAt == nil {
		t.Fatalf("PUT returned %+v, want the stored resource %+v with updated_at set", put, saved)
	}
	got := getPrefs(t, f, tok)
	if got.PreferencesRequest != saved || got.UpdatedAt == nil || !got.UpdatedAt.Equal(*put.UpdatedAt) {
		t.Fatalf("GET after PUT = %+v, want the PUT's body %+v", got, put)
	}

	// A second PUT replaces the whole look (upsert, one row per person).
	r = f.AuthedJSON(t, http.MethodPut, prefsPath, tok, prefsBody("emerald", "auto", "bottom", false, "comfortable", "off", true))
	if r.Status != http.StatusOK {
		t.Fatalf("second PUT: %d %s", r.Status, r.Body)
	}
	second := ports.PreferencesRequest{Palette: "emerald", Mode: "auto", Dock: "bottom", AutoHideDock: false, Density: "comfortable", Transparency: "off", Shortcuts: true}
	if got := getPrefs(t, f, tok); got.PreferencesRequest != second {
		t.Fatalf("GET after second PUT = %+v, want %+v", got, second)
	}
}

func TestHTTP_Preferences_PerPersonNotPerTenant(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "prefa")
	b := f.RegisterAndLogin(t, "prefb")
	// A member of A holds no role at all: saving their own look needs no permission.
	_, memberTok := f.CreateMemberAndLogin(t, a, "prefmember")

	if r := f.AuthedJSON(t, http.MethodPut, prefsPath, a.AccessToken, prefsBody("coral", "dark", "side", true, "compact", "off", true)); r.Status != http.StatusOK {
		t.Fatalf("owner PUT: %d %s", r.Status, r.Body)
	}
	defaults := ports.PreferencesRequest{Palette: "iris", Mode: "light", Dock: "bottom", AutoHideDock: false, Density: "comfortable", Transparency: "glass", Shortcuts: true}
	if got := getPrefs(t, f, b.AccessToken); got.PreferencesRequest != defaults || got.UpdatedAt != nil {
		t.Fatalf("another company's owner sees %+v, want defaults", got)
	}
	if got := getPrefs(t, f, memberTok); got.PreferencesRequest != defaults || got.UpdatedAt != nil {
		t.Fatalf("another member of the same company sees %+v, want defaults", got)
	}
	if r := f.AuthedJSON(t, http.MethodPut, prefsPath, memberTok, prefsBody("ocean", "light", "bottom", false, "comfortable", "glass", true)); r.Status != http.StatusOK {
		t.Fatalf("member PUT: %d %s", r.Status, r.Body)
	}
	if got := getPrefs(t, f, a.AccessToken); got.Palette != "coral" {
		t.Fatalf("a member's save changed the owner's look: %+v", got)
	}
}

func TestHTTP_Preferences_RefusalsNameTheirFields(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "prefbad")
	tok := owner.AccessToken

	body := prefsBody("magenta", "sepia", "side", true, "compact", "glass", true)
	r := f.AuthedJSON(t, http.MethodPut, prefsPath, tok, body)
	if r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("PUT unlisted values: %d %s, want 422", r.Status, r.Body)
	}
	var e ports.ErrorResponse
	if err := json.Unmarshal(r.Body, &e); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if e.Error != "validation_failed" || len(e.Errors["palette"]) != 1 || e.Errors["palette"][0] != "not_in_list" ||
		len(e.Errors["mode"]) != 1 || e.Errors["mode"][0] != "not_in_list" || len(e.Errors) != 2 {
		t.Fatalf("error body = %+v, want validation_failed with palette and mode not_in_list", e)
	}
	// Nothing was written.
	if got := getPrefs(t, f, tok); got.Palette != "iris" {
		t.Fatalf("a refused PUT stored %+v", got)
	}

	// A missing key is a full-replace error (400, names the field), a wrong type too.
	partial := prefsBody("ocean", "dark", "side", true, "compact", "glass", true)
	delete(partial, "auto_hide_dock")
	noShortcuts := prefsBody("ocean", "dark", "side", true, "compact", "glass", true)
	delete(noShortcuts, "shortcuts")
	if r := f.AuthedJSON(t, http.MethodPut, prefsPath, tok, noShortcuts); r.Status != http.StatusBadRequest {
		t.Fatalf("PUT missing shortcuts: %d %s, want 400", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPut, prefsPath, tok, partial); r.Status != http.StatusBadRequest {
		t.Fatalf("PUT missing key: %d %s, want 400", r.Status, r.Body)
	}
	wrong := prefsBody("ocean", "dark", "side", true, "compact", "glass", true)
	wrong["palette"] = 5
	if r := f.AuthedJSON(t, http.MethodPut, prefsPath, tok, wrong); r.Status != http.StatusBadRequest {
		t.Fatalf("PUT wrong type: %d %s, want 400", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPut, prefsPath, tok, "not an object"); r.Status != http.StatusBadRequest {
		t.Fatalf("PUT garbage: %d %s, want 400", r.Status, r.Body)
	}
}

func TestHTTP_Preferences_RequireSignIn(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	if r := f.AuthedJSON(t, http.MethodGet, prefsPath, "", nil); r.Status != http.StatusUnauthorized {
		t.Fatalf("anon GET: %d, want 401", r.Status)
	}
	if r := f.AuthedJSON(t, http.MethodPut, prefsPath, "", prefsBody("iris", "light", "bottom", false, "comfortable", "glass", true)); r.Status != http.StatusUnauthorized {
		t.Fatalf("anon PUT: %d, want 401", r.Status)
	}
}
