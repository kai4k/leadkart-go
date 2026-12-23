//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	companysettingsports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

const documentSettingsPath = "/api/v1/company/document-settings"

// ADR 0091 end to end: a company saves its letterhead, signature, print bank and copy labels; a
// replayed save writes once, the account number is never read back, and a member without the
// permission neither reads nor writes them.
func TestHTTP_DocumentSettings_SaveReadReplay(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewFilesFixture(t)
	owner := f.RegisterAndLogin(t, "docsettings")

	read := func(token string) companysettingsports.DocumentSettingsDto {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, documentSettingsPath, token, nil)
		f.WantStatus(t, "read document settings", r, http.StatusOK)
		return hosttest.DecodeInto[companysettingsports.DocumentSettingsDto](t, r.Body)
	}
	if got := read(owner.AccessToken); got.Version != 0 || got.SignatoryTitle == "" || len(got.CopyLabels["invoice"]) != 3 {
		t.Fatalf("defaults: %+v", got)
	}

	upload := func(purpose string) string {
		t.Helper()
		r := f.Upload(t, owner.AccessToken, uuid.NewString(), hosttest.NewUploadForm(t, purpose, hosttest.SmallPNG(t)))
		f.WantStatus(t, "upload "+purpose, r, http.StatusCreated)
		return hosttest.DecodeInto[documentsports.CreatedDto](t, r.Body).ID
	}
	logo, signature := upload("letterhead_logo"), upload("signature")

	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/company/bank-accounts", owner.AccessToken, companysettingsports.BankAccountRequest{
		Name: "HDFC current", Bank: "HDFC Bank", IFSC: "HDFC0000123", AccountNumber: "50100012345678",
	})
	f.WantStatus(t, "add the bank account", r, http.StatusCreated)
	account := hosttest.DecodeInto[companysettingsports.BankAccountDto](t, r.Body)

	body := map[string]any{
		"logo_file_id": logo, "signature_file_id": signature, "print_bank_account_id": account.ID,
		"phone": "9876500002", "upi_id": "acme@hdfc", "show_upi_qr": true, "expected_version": 0,
		"copy_labels": map[string][]string{"invoice": {"Original"}},
	}
	command := map[string]string{"X-Command-Id": uuid.NewString()}
	first := f.DoWithHeaders(t, http.MethodPut, documentSettingsPath, owner.AccessToken, body, command)
	f.WantStatus(t, "save", first, http.StatusOK)
	replay := f.DoWithHeaders(t, http.MethodPut, documentSettingsPath, owner.AccessToken, body, command)
	f.WantStatus(t, "replayed save", replay, http.StatusOK)

	got := read(owner.AccessToken)
	if got.Version != 1 || got.LogoFileID != logo || got.SignatureFileID != signature || got.Phone != "+919876500002" || !got.ShowUPIQR {
		t.Errorf("saved settings: %+v", got)
	}
	if b := got.PrintBankAccount; b == nil || b.ID != account.ID || b.AccountNumberMasked != "****5678" {
		t.Errorf("print bank: %+v", got.PrintBankAccount)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(replay.Body, &raw); err != nil || string(raw["version"]) != "1" {
		t.Errorf("replay body: %s", replay.Body)
	}
	// read before any other write: one audit row for the save and its replay
	if audited := hosttest.WriteAuditRows(t, f.Pool, "PUT "+documentSettingsPath, "", ""); len(audited) != 1 {
		t.Errorf("audit rows = %d, want 1: %+v", len(audited), audited)
	}

	stale := f.AuthedJSON(t, http.MethodPut, documentSettingsPath, owner.AccessToken, body)
	f.WantStatus(t, "stale save", stale, http.StatusConflict)

	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.LoginToken(t, rep.Email, rep.Password)
	f.WantStatus(t, "rep reads", f.AuthedJSON(t, http.MethodGet, documentSettingsPath, repTok, nil), http.StatusForbidden)
	f.WantStatus(t, "rep saves", f.AuthedJSON(t, http.MethodPut, documentSettingsPath, repTok, body), http.StatusForbidden)
}

// A LeadKart operator inside a company reads its document settings; writing them takes an
// impersonation session, as for the commerce policy.
func TestHTTP_DocumentSettings_OperatorInScope(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewFilesFixture(t)
	p := permission.IdentityPermissions.Platform
	company := f.RegisterAndLogin(t, "docscope")
	operator := hosttest.MintOperatorJWTExact(t, f, "", []string{p.TenantsView, p.ImpersonationManage}, false)
	inside := map[string]string{"X-Tenant-Id": company.TenantID, "X-Tenant-Scope-Reason": "support ticket 7401"}
	body := map[string]any{"jurisdiction": "Indore", "expected_version": 0}

	f.WantStatus(t, "operator reads", f.DoWithHeaders(t, http.MethodGet, documentSettingsPath, operator, nil, inside), http.StatusOK)
	f.WantStatus(t, "operator writes in scope", f.DoWithHeaders(t, http.MethodPut, documentSettingsPath, operator, body, inside), http.StatusForbidden)

	session := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", operator,
		ports.CreateImpersonationSessionRequest{TargetTenantID: company.TenantID, Reason: "document settings", DurationMinutes: 30})
	f.WantStatus(t, "start impersonation", session, http.StatusCreated)
	acting := hosttest.DecodeInto[ports.CreateImpersonationSessionResponse](t, session.Body).AccessToken

	saved := f.AuthedJSON(t, http.MethodPut, documentSettingsPath, acting, body)
	f.WantStatus(t, "operator saves while impersonating", saved, http.StatusOK)
	if got := hosttest.DecodeInto[companysettingsports.DocumentSettingsDto](t, saved.Body); got.Version != 1 || got.Jurisdiction != "Indore" {
		t.Errorf("saved: %+v", got)
	}
}
