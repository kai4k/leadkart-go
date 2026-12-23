//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	csports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// Impersonated changes: the settings row and the history name no membership the
// tenant does not have, and the history shows that support made the change
// WITHOUT handing the raw operator person id to tenant readers (review M5, L5).
func TestHTTP_CompanySettings_AnImpersonatedChangeIsAttributedToSupportNotToAFakeMember(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	reg := f.RegisterAndLogin(t, "cs-imp")
	_, sess := f.OpenImpersonation(t, reg.TenantID)

	patched := f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, sess.AccessToken,
		hosttest.CsPatch(0, "", map[string]map[string]any{"expiry": {"stop_months_before": 2}}))
	if patched.Status != http.StatusOK {
		t.Fatalf("impersonated patch: %d %s", patched.Status, patched.Body)
	}
	got := hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsSettings, reg.AccessToken, nil), http.StatusOK)
	if got.UpdatedByMembershipID != "" {
		t.Fatalf("updated_by_membership_id = %q: an impersonation session is not a membership of the tenant", got.UpdatedByMembershipID)
	}
	hist := hosttest.CsDecode[csports.ListHistoryResponse](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsHistory, reg.AccessToken, nil), http.StatusOK)
	if len(hist.Items) == 0 {
		t.Fatal("no history")
	}
	last := hist.Items[0]
	if last.ActorMembershipID != "" {
		t.Fatalf("history actor_membership_id = %q: not a membership of the tenant", last.ActorMembershipID)
	}
	if !last.ChangedBySupport {
		t.Fatal("the history must show that LeadKart support made the change")
	}
}

// The tax gate on a GST rate edit: a caller with the manage permission only is
// refused (review M7).
func TestHTTP_CompanySettings_EditingAGSTRateNeedsTheTaxPermission(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	reg := f.RegisterAndLogin(t, "cs-ratepatch")
	p := permission.IdentityPermissions.CompanySettings
	rate := hosttest.CsDecode[csports.GSTRateChangedDto](t, f.AuthedJSON(t, http.MethodPost, hosttest.CsRates, reg.AccessToken,
		map[string]any{"rate_bps": 500, "label": "GST 5%", "confirmed_by": "A. Mehta", "confirmed_on": "2026-10-30", "reason": "per CA"}), http.StatusCreated)

	manageOnly := hosttest.CsTokenAt(t, f, reg, 10, p.Read, p.Manage)
	r := f.AuthedJSON(t, http.MethodPatch, hosttest.CsRates+"/"+rate.ID, manageOnly, map[string]any{"label": "GST five", "reason": "rename"})
	if r.Status != http.StatusForbidden {
		t.Fatalf("a manage-only caller editing a rate: %d %s, want 403", r.Status, r.Body)
	}
	after := hosttest.CsDecode[csports.ListGSTRatesResponse](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsRates, reg.AccessToken, nil), http.StatusOK)
	if after.Items[0].Label != "GST 5%" {
		t.Fatalf("the refused edit changed the rate: %+v", after.Items[0])
	}
}

// A rate edit that names a field it cannot change is refused, not a 200 that
// does nothing; a settings group named twice is refused too (review M4).
func TestHTTP_CompanySettings_BodiesAreStrict(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	reg := f.RegisterAndLogin(t, "cs-strict")
	rate := hosttest.CsDecode[csports.GSTRateChangedDto](t, f.AuthedJSON(t, http.MethodPost, hosttest.CsRates, reg.AccessToken,
		map[string]any{"rate_bps": 500, "label": "GST 5%", "confirmed_by": "A. Mehta", "confirmed_on": "2026-10-30", "reason": "per CA"}), http.StatusCreated)

	r := f.AuthedJSON(t, http.MethodPatch, hosttest.CsRates+"/"+rate.ID, reg.AccessToken, map[string]any{"rate_bps": 1800, "reason": "rate moved to 18"})
	if r.Status != http.StatusBadRequest || hosttest.ErrorCode(t, r.Body) != "invalid_body" {
		t.Fatalf("an edit naming rate_bps: %d %s, want 400 invalid_body", r.Status, r.Body)
	}
	dup := f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, reg.AccessToken,
		json.RawMessage(`{"expected_version":1,"changes":{"expiry":{"stop_months_before":5},"expiry":{"stop_months_before":2}}}`))
	if dup.Status != http.StatusBadRequest || hosttest.ErrorCode(t, dup.Body) != "invalid_body" {
		t.Fatalf("a duplicate group: %d %s, want 400 invalid_body", dup.Status, dup.Body)
	}
}

// Two saves based on the same version of an EXISTING policy row: exactly one
// wins and the rest are 409, never a 500 (the row lock serialises them; review
// M7: the shipped test raced at version 0, where the INSERT serialises savers).
func TestHTTP_CompanySettings_ConcurrentSavesOnASeededRowAreConflictsNotErrors(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	reg := f.RegisterAndLogin(t, "cs-race")
	version := hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, reg.AccessToken,
		hosttest.CsPatch(0, "", map[string]map[string]any{"expiry": {"stop_months_before": 2}})), http.StatusOK).Version

	// Several rounds: without the row lock the losers of one round fail on the
	// history primary key only when the saves truly overlap.
	const savers, rounds = 8, 12
	for round := range rounds {
		statuses := make(chan int, savers)
		var wg sync.WaitGroup
		for i := range savers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r := f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, reg.AccessToken,
					hosttest.CsPatch(version, "", map[string]map[string]any{"expiry": {"warning_days": []int{100 + round*savers + i}}}))
				statuses <- r.Status
			}()
		}
		wg.Wait()
		close(statuses)
		ok, conflict := 0, 0
		for s := range statuses {
			switch s {
			case http.StatusOK:
				ok++
			case http.StatusConflict:
				conflict++
			default:
				t.Errorf("round %d: a concurrent save answered %d, want 200 or 409", round, s)
			}
		}
		if ok != 1 || conflict != savers-1 {
			t.Fatalf("round %d: 200s = %d, 409s = %d, want exactly one winner and %d conflicts", round, ok, conflict, savers-1)
		}
		version++
	}
}
