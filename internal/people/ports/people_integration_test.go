//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.

package ports_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/people/ports"
)

const (
	rulesPath    = "/api/v1/people/workday-rules"
	holidaysPath = "/api/v1/people/holidays"
)

// The workday rules default until saved, a replayed save writes once, a stale save is refused, and a
// member without people.configure reads but does not change them.
func TestHTTP_WorkdayRules(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewFilesFixture(t) // behind the public chain: the replay needs the idempotency inbox
	owner := f.RegisterAndLogin(t, "workday")

	got := hosttest.CsDecode[ports.WorkdayPolicyDto](t, f.AuthedJSON(t, http.MethodGet, rulesPath, owner.AccessToken, nil), http.StatusOK)
	if got.Version != 0 || got.WorkStartMinute == 0 {
		t.Fatalf("defaults: %+v", got)
	}
	body := map[string]any{"expected_version": 0, "late_grace_minutes": 20, "weekly_off_weekdays": []int{0}, "saturday_off_weeks": []int{4, 2}}
	command := map[string]string{"X-Command-Id": uuid.NewString()}
	for range 2 {
		saved := hosttest.CsDecode[ports.WorkdayPolicyDto](t, f.DoWithHeaders(t, http.MethodPatch, rulesPath, owner.AccessToken, body, command), http.StatusOK)
		if saved.Version != 1 || saved.LateGraceMinutes != 20 || len(saved.SaturdayOffWeeks) != 2 {
			t.Fatalf("saved: %+v", saved)
		}
	}
	if rows := hosttest.WriteAuditRows(t, f.Pool, "PATCH "+rulesPath, "", ""); len(rows) != 1 {
		t.Errorf("audit rows = %d, want 1: %+v", len(rows), rows)
	}
	f.WantStatus(t, "stale save", f.AuthedJSON(t, http.MethodPatch, rulesPath, owner.AccessToken, body), http.StatusConflict)

	_, member := f.CreateMemberAndLogin(t, owner, "rep")
	f.WantStatus(t, "member changes", f.AuthedJSON(t, http.MethodPatch, rulesPath, member, body), http.StatusForbidden)
}

// One active holiday per date; a deactivated one frees the date; another company sees none of it.
func TestHTTP_Holidays(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "holidays")

	add := func() hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPost, holidaysPath, owner.AccessToken,
			ports.CreateHolidayRequest{OnDate: "2027-01-26", Name: "Republic Day", Kind: "public"})
	}
	list := func(token string) []ports.HolidayDto {
		t.Helper()
		return hosttest.CsDecode[ports.ListHolidaysResponse](t, f.AuthedJSON(t, http.MethodGet, holidaysPath+"?year=2027", token, nil), http.StatusOK).Items
	}
	first := hosttest.CsDecode[ports.CreatedHolidayResponse](t, add(), http.StatusCreated)
	taken := add()
	f.WantStatus(t, "same date", taken, http.StatusConflict)
	if code := hosttest.ErrorCode(t, taken.Body); code != ports.ErrCodeHolidayDateTaken {
		t.Errorf("code = %q", code)
	}
	one := holidaysPath + "/" + first.ID
	f.WantStatus(t, "rename", f.AuthedJSON(t, http.MethodPatch, one, owner.AccessToken, ports.RenameHolidayRequest{Name: "Gantantra Diwas"}), http.StatusNoContent)
	f.WantStatus(t, "deactivate", f.AuthedJSON(t, http.MethodPost, one+"/deactivate", owner.AccessToken, ports.DeactivateHolidayRequest{Reason: "moved"}), http.StatusNoContent)
	f.WantStatus(t, "add on the freed date", add(), http.StatusCreated)
	f.WantStatus(t, "reactivate onto a taken date", f.AuthedJSON(t, http.MethodPost, one+"/reactivate", owner.AccessToken, nil), http.StatusConflict)
	if items := list(owner.AccessToken); len(items) != 2 {
		t.Fatalf("list: %+v", items)
	}

	other := f.RegisterAndLogin(t, "holidaysother")
	if items := list(other.AccessToken); len(items) != 0 {
		t.Errorf("another company sees: %+v", items)
	}
	f.WantStatus(t, "another company renames", f.AuthedJSON(t, http.MethodPatch, one, other.AccessToken, ports.RenameHolidayRequest{Name: "x"}), http.StatusNotFound)
}
