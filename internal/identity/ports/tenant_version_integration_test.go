//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// C5-1 end to end: the five tenant sections carry the company's version; a stale expected_version is a 409
// that changes nothing and names the current version; an edit that changes nothing leaves the version.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

func TestHTTP_TenantSections_OptimisticConcurrency(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "tenantversion")
	path := "/api/v1/tenants/" + owner.TenantID

	version := func() int64 {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, path, owner.AccessToken, nil)
		var dto struct {
			Version int64 `json:"version"`
		}
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &dto) != nil {
			t.Fatalf("get tenant: %d %s", r.Status, r.Body)
		}
		return dto.Version
	}
	patch := func(section string, body map[string]any) hosttest.HttpResp {
		t.Helper()
		return f.AuthedJSON(t, http.MethodPatch, path+"/"+section, owner.AccessToken, body)
	}
	if v := version(); v != 0 {
		t.Fatalf("a company never edited is at version %d, want 0", v)
	}

	// an edit made at the current version lands and moves the version, and the answer carries it
	r := patch("profile", map[string]any{"legal_name": "Renamed Pharma Pvt Ltd", "display_name": "Renamed", "expected_version": 0})
	var after struct {
		Version int64 `json:"version"`
	}
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &after) != nil || after.Version != 1 {
		t.Fatalf("profile at version 0: %d %s, want 200 at version 1", r.Status, r.Body)
	}

	// a second admin who still holds version 0 is refused, told the current version, and nothing changes
	r = patch("profile", map[string]any{"legal_name": "Other Pharma", "display_name": "Other", "expected_version": 0})
	var conflict struct {
		Error          string `json:"error"`
		CurrentVersion *int64 `json:"current_version"`
	}
	if r.Status != http.StatusConflict || json.Unmarshal(r.Body, &conflict) != nil || conflict.Error != "tenant_version_conflict" || conflict.CurrentVersion == nil || *conflict.CurrentVersion != 1 {
		t.Fatalf("stale profile edit: %d %s, want 409 tenant_version_conflict with current_version 1", r.Status, r.Body)
	}
	if v := version(); v != 1 {
		t.Errorf("a refused edit moved the version to %d", v)
	}

	// every other section checks the same version
	for section, body := range map[string]map[string]any{
		"statutory":           {"gst_number": "", "pan_number": ""},
		"display-preferences": {"locale": "en-IN", "time_zone": "Asia/Kolkata", "date_format": "DD/MM/YYYY", "currency": "INR"},
	} {
		body["expected_version"] = 0
		if r := patch(section, body); r.Status != http.StatusConflict {
			t.Errorf("%s at the stale version 0: %d %s, want 409", section, r.Status, r.Body)
		}
	}

	// the same section re-sent unchanged does not move the version
	patchBody := map[string]any{"legal_name": "Renamed Pharma Pvt Ltd", "display_name": "Renamed", "expected_version": 1}
	if r := patch("profile", patchBody); r.Status != http.StatusOK {
		t.Fatalf("unchanged re-send: %d %s", r.Status, r.Body)
	}
	if v := version(); v != 1 {
		t.Errorf("an edit that changed nothing moved the version to %d", v)
	}

	// without expected_version the edit is last-write-wins, as before
	if r := patch("profile", map[string]any{"legal_name": "Last Writer Pvt Ltd", "display_name": "Last"}); r.Status != http.StatusOK {
		t.Fatalf("edit without expected_version: %d %s", r.Status, r.Body)
	}
	if v := version(); v != 2 {
		t.Errorf("version after the unchecked edit = %d, want 2", v)
	}
}
