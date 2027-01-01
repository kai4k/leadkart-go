package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/preference/preferencetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// The wire shape of the signed-in person's look: never saved answers updated_at null, an
// unlisted value is a 422 naming its fields, a key left out is a 400.
func TestPreferences_OnTheWire(t *testing.T) {
	t.Parallel()
	repo := preferencetest.NewFakeRepository()
	a := app.Application{}
	a.Queries.GetPreferences = query.NewGetPreferencesHandler(repo)
	a.Commands.SavePreferences = command.NewSavePreferencesHandler(repo, time.Now)
	const path = "/api/v1/auth/me/preferences"
	body := func(palette, mode string) string {
		return `{"palette":"` + palette + `","mode":"` + mode + `","dock":"side","auto_hide_dock":true,"density":"compact","transparency":"off","shortcuts":false}`
	}

	rec := azServeApp(t, a, azClaims(), http.MethodGet, path, "")
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil || rec.Code != http.StatusOK || len(raw) != 8 || string(raw["updated_at"]) != "null" {
		t.Fatalf("never saved: %d %s, want 8 keys with updated_at null", rec.Code, rec.Body)
	}

	rec = azServeApp(t, a, azClaims(), http.MethodPut, path, body("neon", "dim"))
	var er ports.ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil || rec.Code != http.StatusUnprocessableEntity || er.Error != ports.ErrCodeValidationFailed ||
		!slices.Equal(er.Errors["palette"], []string{"not_in_list"}) || !slices.Equal(er.Errors["mode"], []string{"not_in_list"}) {
		t.Errorf("unlisted values: %d %s, want 422 validation_failed on palette and mode", rec.Code, rec.Body)
	}

	rec = azServeApp(t, a, azClaims(), http.MethodPut, path, `{"palette":"ocean"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("keys left out: %d %s, want 400", rec.Code, rec.Body)
	}

	rec = azServeApp(t, a, azClaims(), http.MethodPut, path, body("ocean", "dark"))
	var got ports.PreferencesDto
	want := ports.PreferencesRequest{Palette: "ocean", Mode: "dark", Dock: "side", AutoHideDock: true, Density: "compact", Transparency: "off"}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK || got.PreferencesRequest != want || got.UpdatedAt == nil {
		t.Errorf("save: %d %s, want the stored look with updated_at", rec.Code, rec.Body)
	}
}

// Capabilities carries the password policy of the token's own company, under these keys.
func TestCapabilities_CarriesTheCallersCompanyPasswordPolicy(t *testing.T) {
	t.Parallel()
	companies := tenanttest.NewFakeRepository()
	addAcme(t, companies)
	require.NoError(t, companies.UpdateByID(t.Context(), tenancy.ID(azTenant), func(tn *tenant.Tenant) (bool, error) {
		p, err := tenant.NewPasswordPolicy(14, false, false, false, false, 8, 20)
		if err != nil {
			return false, err
		}
		return true, tn.UpdateSettings(tenant.NewSettings(p), lookupClock())
	}))
	a := capabilitiesApp(t)
	a.Queries.GetOwnPasswordPolicy = query.NewGetOwnPasswordPolicyHandler(companies)

	rec := azServeApp(t, a, azClaims(), http.MethodGet, "/api/v1/auth/me/capabilities", "")
	var got struct {
		PasswordPolicy map[string]any `json:"password_policy"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, map[string]any{
		"min_length": 14.0, "max_length": 1024.0, "requires_uppercase": false,
		"requires_lowercase": false, "requires_digit": false, "requires_symbol": false,
	}, got.PasswordPolicy)
}

// A company policy that cannot be read is a failed request, never the default rules.
func TestCapabilities_AFailedPasswordPolicyReadIsAnError(t *testing.T) {
	t.Parallel()
	a := capabilitiesApp(t)
	a.Queries.GetOwnPasswordPolicy = query.NewGetOwnPasswordPolicyHandler(tenanttest.NewFakeRepository())

	rec := azServeApp(t, a, azClaims(), http.MethodGet, "/api/v1/auth/me/capabilities", "")
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
}
