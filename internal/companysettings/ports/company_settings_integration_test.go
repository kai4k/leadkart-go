//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// End-to-end tests for the company commerce settings routes (ADR 0070): the
// policy read, the versioned patch (stale save is 409), field refusals with
// stable codes, the Owner / Admin tier rule, the GST rate list and the history.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	csports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

func TestHTTP_CompanySettings_ReadsDefaultsPatchesAndKeepsHistory(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	reg := f.RegisterAndLogin(t, "cs-flow")
	tok := reg.AccessToken

	// A company with nothing stored reads the defaults at version 0; GST starts empty.
	got := hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsSettings, tok, nil), http.StatusOK)
	if got.Version != 0 || got.Policy.Expiry.StopMonthsBefore != 1 || len(got.Policy.Tax.GSTRates) != 0 {
		t.Fatalf("defaults = v%d expiry %d rates %d", got.Version, got.Policy.Expiry.StopMonthsBefore, len(got.Policy.Tax.GSTRates))
	}
	if got.Policy.DrugSchedule.Mode != commercepolicy.DrugScheduleOptional {
		t.Fatalf("drug schedule default = %q", got.Policy.DrugSchedule.Mode)
	}
	var meta *commercepolicy.SettingInfo
	for i := range got.Options {
		if got.Options[i].Key == "expiry.stop_months_before" {
			meta = &got.Options[i]
		}
	}
	if meta == nil || meta.Permission != commercepolicy.PermissionManage || string(meta.Default) != "1" {
		t.Fatalf("option metadata for expiry.stop_months_before = %+v", meta)
	}

	// Patch: the response is the updated policy at the next version.
	patched := hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, tok,
		hosttest.CsPatch(got.Version, "", map[string]map[string]any{"expiry": {"stop_months_before": 3}})), http.StatusOK)
	if patched.Version != 1 || patched.Policy.Expiry.StopMonthsBefore != 3 {
		t.Fatalf("patched = v%d expiry %d", patched.Version, patched.Policy.Expiry.StopMonthsBefore)
	}

	// A stale save is a 409 that names the version to reload, and changes nothing.
	stale := f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, tok,
		hosttest.CsPatch(0, "", map[string]map[string]any{"expiry": {"stop_months_before": 6}}))
	if stale.Status != http.StatusConflict || hosttest.ErrorCode(t, stale.Body) != "settings_version_conflict" {
		t.Fatalf("stale save: %d %s", stale.Status, stale.Body)
	}
	var conflict csports.ErrorResponse
	if err := json.Unmarshal(stale.Body, &conflict); err != nil || conflict.CurrentVersion == nil || *conflict.CurrentVersion != 1 {
		t.Fatalf("conflict body %s: %v", stale.Body, err)
	}
	again := hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsSettings, tok, nil), http.StatusOK)
	if again.Version != 1 || again.Policy.Expiry.StopMonthsBefore != 3 {
		t.Fatalf("a stale save changed the policy: v%d expiry %d", again.Version, again.Policy.Expiry.StopMonthsBefore)
	}

	// A patch equal to the current policy does not move the version.
	same := hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, tok,
		hosttest.CsPatch(1, "", map[string]map[string]any{"expiry": {"stop_months_before": 3}})), http.StatusOK)
	if same.Version != 1 {
		t.Fatalf("a no-op patch moved the version to %d", same.Version)
	}

	// A tax setting needs a reason; with one it is stored and recorded.
	noReason := f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, tok,
		hosttest.CsPatch(1, "", map[string]map[string]any{"invoice": {"round_off": "nearest_rupee"}}))
	if noReason.Status != http.StatusUnprocessableEntity || !slices.Equal(hosttest.CsFieldErrors(t, noReason)["reason"], []string{"required"}) {
		t.Fatalf("a tax change without a reason: %d %s", noReason.Status, noReason.Body)
	}
	taxed := hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, tok,
		hosttest.CsPatch(1, "per CA letter 12 Nov", map[string]map[string]any{"invoice": {"round_off": "nearest_rupee"}})), http.StatusOK)
	if taxed.Version != 2 || taxed.Policy.Invoice.RoundOff != "nearest_rupee" {
		t.Fatalf("taxed = v%d %q", taxed.Version, taxed.Policy.Invoice.RoundOff)
	}

	// History: newest first, the whole policy, the keys, the actor and the reason.
	hist := hosttest.CsDecode[csports.ListHistoryResponse](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsHistory, tok, nil), http.StatusOK)
	if len(hist.Items) != 2 || hist.Items[0].Version != 2 || hist.Items[1].Version != 1 {
		t.Fatalf("history = %+v", hist.Items)
	}
	if hist.Items[0].Reason != "per CA letter 12 Nov" || !slices.Equal(hist.Items[0].ChangedKeys, []string{"invoice.round_off"}) ||
		hist.Items[0].ActorMembershipID != reg.MembershipID || hist.Items[1].Policy.Expiry.StopMonthsBefore != 3 {
		t.Fatalf("history entry = %+v", hist.Items[0])
	}
	page := hosttest.CsDecode[csports.ListHistoryResponse](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsHistory+"?page_size=1", tok, nil), http.StatusOK)
	if len(page.Items) != 1 || !page.HasMore || page.NextCursor == "" {
		t.Fatalf("first page = %+v", page)
	}
	next := hosttest.CsDecode[csports.ListHistoryResponse](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsHistory+"?page_size=1&cursor="+page.NextCursor, tok, nil), http.StatusOK)
	if len(next.Items) != 1 || next.Items[0].Version != 1 || next.HasMore {
		t.Fatalf("second page = %+v", next)
	}
	if r := f.AuthedJSON(t, http.MethodGet, hosttest.CsHistory+"?cursor=not-a-cursor", tok, nil); r.Status != http.StatusBadRequest {
		t.Fatalf("a bad cursor: %d %s", r.Status, r.Body)
	}
}

func TestHTTP_CompanySettings_RefusalsNameTheSettingWithStableCodes(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "cs-refuse").AccessToken
	patch := func(v int64, reason string, changes map[string]map[string]any) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, tok, hosttest.CsPatch(v, reason, changes))
	}
	cases := []struct {
		name    string
		changes map[string]map[string]any
		field   string
		code    string
	}{
		{"expiry below the legal limit", map[string]map[string]any{"expiry": {"stop_months_before": -1}}, "expiry.stop_months_before", "out_of_range"},
		{"expiry not a number", map[string]map[string]any{"expiry": {"stop_months_before": "soon"}}, "expiry.stop_months_before", "invalid_type"},
		{"not an option", map[string]map[string]any{"eway": {"enforcement": "maybe"}}, "eway.enforcement", "not_an_option"},
		{"too many warning days", map[string]map[string]any{"expiry": {"warning_days": []int{1, 2, 3, 4, 5}}}, "expiry.warning_days", "too_many"},
		{"unknown setting", map[string]map[string]any{"expiry": {"grace_days": 5}}, "expiry.grace_days", "unknown_setting"},
		{"gst rates are not patched", map[string]map[string]any{"tax": {"gst_rates": []any{}}}, "tax.gst_rates", "managed_elsewhere"},
		{"percent advance needs a value", map[string]map[string]any{"payment": {"advance_mode": "percent"}}, "payment.advance_value", "value_required"},
		{"default outside the allowed set", map[string]map[string]any{"fulfilment": {"shortage_allowed": []string{"refuse"}}}, "fulfilment.shortage_default", "not_in_allowed"},
		// S05: PREFIX/YY-YY/NNNNN must fit Rule 46(b)'s 16 characters.
		{"an invoice prefix past the 16-character number", map[string]map[string]any{"doc": {"invoice_prefix": "INVCE"}}, "doc.invoice_prefix", "too_long"},
		{"a credit-note prefix past the 16-character number", map[string]map[string]any{"doc": {"credit_note_prefix": "CREDIT"}}, "doc.credit_note_prefix", "too_long"},
		{"the cancellation notes' prefix", map[string]map[string]any{"doc": {"credit_note_prefix": "CN"}}, "doc.credit_note_prefix", "duplicate"},
	}
	for _, tc := range cases {
		r := patch(0, "because", tc.changes)
		if r.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, r.Body) != "validation_failed" {
			t.Errorf("%s: %d %s", tc.name, r.Status, r.Body)
			continue
		}
		if got := hosttest.CsFieldErrors(t, r)[tc.field]; len(got) == 0 || got[0] != tc.code {
			t.Errorf("%s: errors = %v, want %s: [%s]", tc.name, hosttest.CsFieldErrors(t, r), tc.field, tc.code)
		}
	}
	missing := f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, tok, map[string]any{"changes": map[string]any{}})
	errs := hosttest.CsFieldErrors(t, missing)
	if missing.Status != http.StatusUnprocessableEntity || errs["expected_version"][0] != "required" || errs["changes"][0] != "required" {
		t.Errorf("missing expected_version and changes: %d %s", missing.Status, missing.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, tok, map[string]any{"expected_version": 0, "changes": map[string]any{"expiry": 5}}); r.Status != http.StatusBadRequest {
		t.Errorf("a group that is not an object: %d %s", r.Status, r.Body)
	}
	// Nothing above changed the policy.
	got := hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsSettings, tok, nil), http.StatusOK)
	if got.Version != 0 {
		t.Errorf("refusals moved the version to %d", got.Version)
	}
}

// Owner ruling 2026-11-23: only the company's Owner / Admin tier changes the
// settings. A grant below the tier is inert; the permission split between
// manage and tax.manage is enforced per changed key.
func TestHTTP_CompanySettings_OnlyTheAdminTierChangesThem(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	reg := f.RegisterAndLogin(t, "cs-tier")
	p := permission.IdentityPermissions.CompanySettings
	credit := hosttest.CsPatch(0, "r", map[string]map[string]any{"credit": {"enabled": false}})

	manager := hosttest.CsTokenAt(t, f, reg, 20, p.Read, p.Manage, p.TaxManage)
	if r := f.AuthedJSON(t, http.MethodGet, hosttest.CsSettings, manager, nil); r.Status != http.StatusOK {
		t.Errorf("a manager may read the policy: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, manager, credit); r.Status != http.StatusForbidden {
		t.Errorf("a manager holding the write grants is refused: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, hosttest.CsRates, manager, map[string]any{"rate_bps": 500, "label": "GST 5%", "confirmed_by": "A", "confirmed_on": "2026-01-01", "reason": "r"}); r.Status != http.StatusForbidden {
		t.Errorf("a manager may not add a rate: %d %s", r.Status, r.Body)
	}
	noGrant := hosttest.CsTokenAt(t, f, reg, 50, permission.IdentityPermissions.Notifications.Inbox.Read)
	if r := f.AuthedJSON(t, http.MethodGet, hosttest.CsSettings, noGrant, nil); r.Status != http.StatusForbidden {
		t.Errorf("a member without company_settings.read: %d %s", r.Status, r.Body)
	}

	// An admin-tier role holding manage only: non-tax keys pass, tax keys are refused by name.
	manageOnly := hosttest.CsTokenAt(t, f, reg, 10, p.Read, p.Manage)
	if r := f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, manageOnly, credit); r.Status != http.StatusOK {
		t.Errorf("manage-only admin changing credit.enabled: %d %s", r.Status, r.Body)
	}
	tax := f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, manageOnly,
		hosttest.CsPatch(1, "r", map[string]map[string]any{"eway": {"enforcement": "block"}}))
	if tax.Status != http.StatusForbidden || hosttest.ErrorCode(t, tax.Body) != "forbidden" {
		t.Errorf("manage-only admin changing a tax key: %d %s", tax.Status, tax.Body)
	}
	taxOnly := hosttest.CsTokenAt(t, f, reg, 10, p.Read, p.TaxManage)
	other := f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, taxOnly,
		hosttest.CsPatch(1, "", map[string]map[string]any{"credit": {"enabled": true}}))
	if other.Status != http.StatusForbidden {
		t.Errorf("tax-only admin changing a non-tax key: %d %s", other.Status, other.Body)
	}
}

func TestHTTP_CompanySettings_GSTRateListStartsEmptyAndDeactivatesNeverDeletes(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	reg := f.RegisterAndLogin(t, "cs-gst")
	tok := reg.AccessToken
	body := func(rate int, label string) map[string]any {
		return map[string]any{"rate_bps": rate, "label": label, "confirmed_by": "A. Mehta (CA)", "confirmed_on": "2026-10-30", "reason": "per CA"}
	}

	empty := hosttest.CsDecode[csports.ListGSTRatesResponse](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsRates, tok, nil), http.StatusOK)
	if len(empty.Items) != 0 || empty.PolicyVersion != 0 {
		t.Fatalf("a new company has no rate: %+v", empty)
	}
	five := hosttest.CsDecode[csports.GSTRateChangedDto](t, f.AuthedJSON(t, http.MethodPost, hosttest.CsRates, tok, body(500, "GST 5%")), http.StatusCreated)
	if five.ID == "" || !five.Active || five.PolicyVersion != 1 || five.ConfirmedBy != "A. Mehta (CA)" {
		t.Fatalf("created = %+v", five)
	}
	hosttest.CsDecode[csports.GSTRateChangedDto](t, f.AuthedJSON(t, http.MethodPost, hosttest.CsRates, tok, body(1800, "GST 18%")), http.StatusCreated)
	// GST 2.0 (22 Sept 2025): only the slabs 0, 5, 18 and 40% are added; the retired 12% is refused
	if r := f.AuthedJSON(t, http.MethodPost, hosttest.CsRates, tok, body(1200, "GST 12%")); r.Status != http.StatusUnprocessableEntity ||
		!slices.Equal(hosttest.CsFieldErrors(t, r)["rate_bps"], []string{"not_a_gst_slab"}) {
		t.Fatalf("a retired slab: %d %s", r.Status, r.Body)
	}

	dup := f.AuthedJSON(t, http.MethodPost, hosttest.CsRates, tok, body(500, "gst 5%"))
	if dup.Status != http.StatusUnprocessableEntity || !slices.Equal(hosttest.CsFieldErrors(t, dup)["label"], []string{"duplicate"}) {
		t.Fatalf("duplicate rate: %d %s", dup.Status, dup.Body)
	}
	bad := f.AuthedJSON(t, http.MethodPost, hosttest.CsRates, tok, map[string]any{"rate_bps": 20000, "label": "", "confirmed_by": "A", "confirmed_on": "tomorrow"})
	errs := hosttest.CsFieldErrors(t, bad)
	if bad.Status != http.StatusUnprocessableEntity || errs["rate_bps"][0] != "out_of_range" || errs["label"][0] != "required" ||
		errs["confirmed_on"][0] != "invalid_format" || errs["reason"][0] != "required" {
		t.Fatalf("field refusals: %d %s", bad.Status, bad.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, hosttest.CsRates, tok, map[string]any{"label": "x"}); r.Status != http.StatusUnprocessableEntity || hosttest.CsFieldErrors(t, r)["rate_bps"][0] != "required" {
		t.Fatalf("missing rate: %d %s", r.Status, r.Body)
	}

	off := hosttest.CsDecode[csports.GSTRateChangedDto](t, f.AuthedJSON(t, http.MethodPatch, hosttest.CsRates+"/"+five.ID, tok,
		map[string]any{"active": false, "reason": "rate retired"}), http.StatusOK)
	if off.Active || off.PolicyVersion != 3 {
		t.Fatalf("deactivated = %+v", off)
	}
	all := hosttest.CsDecode[csports.ListGSTRatesResponse](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsRates, tok, nil), http.StatusOK)
	active := hosttest.CsDecode[csports.ListGSTRatesResponse](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsRates+"?active=true", tok, nil), http.StatusOK)
	if len(all.Items) != 2 || all.Items[0].RateBps != 500 || len(active.Items) != 1 || active.Items[0].RateBps != 1800 {
		t.Fatalf("all=%+v active=%+v", all.Items, active.Items)
	}
	if r := f.AuthedJSON(t, http.MethodPatch, hosttest.CsRates+"/"+uuid.NewString(), tok, map[string]any{"active": false, "reason": "r"}); r.Status != http.StatusNotFound {
		t.Fatalf("unknown rate: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPatch, hosttest.CsRates+"/not-a-uuid", tok, map[string]any{"active": false, "reason": "r"}); r.Status != http.StatusBadRequest {
		t.Fatalf("bad rate id: %d %s", r.Status, r.Body)
	}
	// The rate list is part of the policy: the settings read shows the same list.
	pol := hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsSettings, tok, nil), http.StatusOK)
	if len(pol.Policy.Tax.GSTRates) != 2 || pol.Version != 3 {
		t.Fatalf("policy rates = %+v v%d", pol.Policy.Tax.GSTRates, pol.Version)
	}

	// A catalogue reader may pick a rate but not add one.
	p := permission.IdentityPermissions
	picker := hosttest.CsTokenAt(t, f, reg, 50, p.Inventory.Catalog.Read)
	if r := f.AuthedJSON(t, http.MethodGet, hosttest.CsRates+"?active=true", picker, nil); r.Status != http.StatusOK {
		t.Errorf("catalogue reader reading the rate list: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, hosttest.CsRates, picker, body(1800, "GST 18%")); r.Status != http.StatusForbidden {
		t.Errorf("catalogue reader adding a rate: %d %s", r.Status, r.Body)
	}
}

func TestHTTP_CompanySettings_TenantsDoNotSeeEachOther(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "cs-iso-a")
	b := f.RegisterAndLogin(t, "cs-iso-b")
	hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, a.AccessToken,
		hosttest.CsPatch(0, "", map[string]map[string]any{"expiry": {"stop_months_before": 5}})), http.StatusOK)
	hosttest.CsDecode[csports.GSTRateChangedDto](t, f.AuthedJSON(t, http.MethodPost, hosttest.CsRates, a.AccessToken,
		map[string]any{"rate_bps": 500, "label": "GST 5%", "confirmed_by": "A", "confirmed_on": "2026-10-30", "reason": "r"}), http.StatusCreated)

	got := hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsSettings, b.AccessToken, nil), http.StatusOK)
	rates := hosttest.CsDecode[csports.ListGSTRatesResponse](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsRates, b.AccessToken, nil), http.StatusOK)
	hist := hosttest.CsDecode[csports.ListHistoryResponse](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsHistory, b.AccessToken, nil), http.StatusOK)
	if got.Version != 0 || got.Policy.Expiry.StopMonthsBefore != 1 || len(rates.Items) != 0 || len(hist.Items) != 0 {
		t.Fatalf("tenant B saw tenant A: v%d expiry %d rates %d history %d", got.Version, got.Policy.Expiry.StopMonthsBefore, len(rates.Items), len(hist.Items))
	}
}

// Review m1: a printed number is unique per company across the invoice and credit-note series. A
// prefix the invoices printed this financial year is refused for the credit notes (their serials would
// print the same numbers again), even after the invoices moved to another prefix.
func TestHTTP_CompanySettings_APrefixTheInvoicesPrintedIsRefusedForCreditNotes(t *testing.T) {
	t.Parallel()
	// The business clock (after the fixtures' GST confirmation date of 30 October 2026) decides the
	// financial year both of the printed numbers and of the series a prefix is judged against.
	at := time.Date(2026, time.November, 2, 6, 30, 0, 0, time.UTC)
	f := hosttest.NewHTTPFixtureOnBusinessClock(t, func() time.Time { return at })
	tok := f.RegisterAndLogin(t, "cs-series").AccessToken
	hosttest.InvoicedOrderID(t, f, tok, "CS-SERIES") // INV/26-27/00001

	cur := hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsSettings, tok, nil), http.StatusOK)
	moved := hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, tok,
		hosttest.CsPatch(cur.Version, "new series name", map[string]map[string]any{"doc": {"invoice_prefix": "TAX"}})), http.StatusOK)
	r := f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, tok,
		hosttest.CsPatch(moved.Version, "reuse the old name", map[string]map[string]any{"doc": {"credit_note_prefix": "INV"}}))
	if r.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, r.Body) != "validation_failed" {
		t.Fatalf("credit-note prefix INV: %d %s", r.Status, r.Body)
	}
	if got := hosttest.CsFieldErrors(t, r)["doc.credit_note_prefix"]; !slices.Equal(got, []string{commercepolicy.CodeDuplicate}) {
		t.Fatalf("errors = %v, want doc.credit_note_prefix: [duplicate]", hosttest.CsFieldErrors(t, r))
	}
}
