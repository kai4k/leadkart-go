//go:build integration

// The company settings component test (ADR 0062): the real application, repositories and seed
// subscriber behind the real routes and permission gates, with the neighbours faked. The rules are
// proven in domain and app, the SQL in adapters.
//
// arch-test:no-timeout-needed — every request carries t.Context().
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.
package service_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/companysettings/ports"
	"github.com/leadkart/leadkart-go/internal/companysettings/service"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

var sharedPG *pgtest.Container //nolint:gochecknoglobals // testcontainers pattern, one per test binary

func TestMain(m *testing.M) {
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) { sharedPG = c })
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil && code == 0 {
		fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
		code = 1
	}
	os.Exit(code)
}

type tokens map[string]*jwt.Claims

func (v tokens) Verify(token string) (*jwt.Claims, error) {
	if c, ok := v[token]; ok {
		return c, nil
	}
	return nil, jwt.ErrInvalidToken
}

type freshStamps struct{}

func (freshStamps) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

// The support caller below is impersonating, so its session is asked about too.
func (freshStamps) IsSessionLive(context.Context, string, string, tenancy.ID) (bool, error) {
	return true, nil
}

func (freshStamps) EndSession(context.Context, string, string) {}

// neighbours answers for Inventory, Orders and Documents: no product carries a class, nothing is
// printed yet, and files are what the test uploaded.
type neighbours struct{ files map[string]string }

func (neighbours) ProductsWithSchedule(context.Context, tenancy.ID) (int64, error) { return 0, nil }

func (neighbours) SeriesThisYear(context.Context, tenancy.ID) (commercepolicy.IssuedSeries, error) {
	return commercepolicy.IssuedSeries{}, nil
}

func (n neighbours) FileInfo(_ context.Context, _ tenancy.ID, id string) (string, bool, error) {
	purpose, found := n.files[id]
	return purpose, found, nil
}

type call func(token, method, path string, body any, want int) map[string]any

// serve builds the module over its own database and returns a caller of its routes and the
// company that registered.
func serve(t *testing.T, files map[string]string) (call, uuid.UUID) {
	t.Helper()
	pool := sharedPG.Pool(t)
	application := service.NewApplication(pool, pg.NewTransactor(pool),
		service.Neighbours{ScheduleUsage: neighbours{}, NumberSeries: neighbours{}, Files: neighbours{files: files}}, time.Now)

	company, member := uuid.New(), uuid.New()
	p := permission.IdentityPermissions.CompanySettings
	adminTier := 10 // the company settings grants count only at the Owner / Admin tier
	claims := func(perms ...string) *jwt.Claims {
		c := &jwt.Claims{
			Rank:     &adminTier,
			TenantID: company.String(), TenantSlug: "acme", MembershipID: member.String(),
			SecurityStamp: "stamp", FamilyID: uuid.NewString(), Permissions: perms,
		}
		c.Subject = uuid.NewString()
		return c
	}
	support := claims(p.Read, p.Manage)
	support.Act = &jwt.ActClaim{Sub: support.Subject, SessionID: uuid.NewString()}
	verifier := tokens{
		"admin":   claims(p.Read, p.Manage, p.TaxManage),
		"manager": claims(p.Read, p.Manage),
		"support": support,
	}

	// The registration event seeds the company's policy, and a redelivery adds nothing.
	handlers := service.NewEventHandlers(application)
	require.Len(t, handlers, 1)
	for range 2 {
		require.NoError(t, handlers[0].Handle(t.Context(), &identityevents.TenantRegisteredV1{TenantID: company}))
	}

	mux := http.NewServeMux()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ports.AddRoutes(mux, log, application, verifier, freshStamps{})
	// An impersonated write asks whether the company is still active.
	active := func(context.Context, string) (authn.TenantScopeState, error) { return authn.TenantScopeActive, nil }
	srv := httptest.NewServer(authn.TenantScope(active, log)(mux))
	t.Cleanup(srv.Close)

	return func(token, method, path string, body any, want int) map[string]any {
		t.Helper()
		var in io.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			require.NoError(t, err)
			in = strings.NewReader(string(raw))
		}
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+"/api/v1/company/"+path, in)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer func() { require.NoError(t, res.Body.Close()) }()
		var out map[string]any
		raw, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.Equal(t, want, res.StatusCode, "%s %s: %s", method, path, raw)
		require.NoError(t, json.Unmarshal(raw, &out))
		return out
	}, company
}

func patch(version int, reason, group, key string, value any) map[string]any {
	return map[string]any{"expected_version": version, "reason": reason, "changes": map[string]any{group: map[string]any{key: value}}}
}

// A new company starts at version 1, changes a setting, and reads who changed it, LeadKart support
// included; adding a GST rate needs the tax permission.
func TestCompanySettings_AChangeIsStoredAndAttributed(t *testing.T) {
	t.Parallel()
	do, _ := serve(t, nil)

	require.EqualValues(t, 1, do("admin", http.MethodGet, "commerce-settings", nil, http.StatusOK)["version"])

	refused := do("admin", http.MethodPatch, "commerce-settings",
		map[string]any{"changes": map[string]any{}}, http.StatusUnprocessableEntity)
	require.Contains(t, refused["errors"], "expected_version")
	require.Contains(t, refused["errors"], "changes")

	do("manager", http.MethodPatch, "commerce-settings", patch(1, "", "expiry", "stop_months_before", 3), http.StatusOK)
	stale := do("admin", http.MethodPatch, "commerce-settings", patch(1, "", "expiry", "stop_months_before", 6), http.StatusConflict)
	require.EqualValues(t, 2, stale["current_version"])
	do("support", http.MethodPatch, "commerce-settings", patch(2, "", "expiry", "stop_months_before", 2), http.StatusOK)

	history, _ := do("admin", http.MethodGet, "commerce-settings/history", nil, http.StatusOK)["items"].([]any)
	require.Len(t, history, 3)
	bySupport, _ := history[0].(map[string]any)
	byManager, _ := history[1].(map[string]any)
	require.Equal(t, true, bySupport["changed_by_support"])
	require.Empty(t, bySupport["actor_membership_id"], "an impersonation session is not a membership of the company")
	require.NotEmpty(t, byManager["actor_membership_id"])

	rate := map[string]any{"rate_bps": 1800, "label": "Cosmetics", "confirmed_by": "CA Mehta", "confirmed_on": "2026-04-01", "reason": "per CA"}
	do("manager", http.MethodPost, "gst-rates", rate, http.StatusForbidden)
	do("admin", http.MethodPost, "gst-rates", rate, http.StatusCreated)
}

// The company adds its bank account and prints it, with its signature, on its documents.
func TestCompanySettings_TheDocumentsPrintTheChosenBankAccount(t *testing.T) {
	t.Parallel()
	signature := uuid.NewString()
	do, _ := serve(t, map[string]string{signature: "signature"})

	account := do("admin", http.MethodPost, "bank-accounts",
		ports.BankAccountRequest{Name: "HDFC current", Bank: "HDFC Bank", IFSC: "HDFC0000123", AccountNumber: "50100012345678"},
		http.StatusCreated)
	do("admin", http.MethodPut, "document-settings", map[string]any{
		"expected_version": 0, "signature_file_id": signature, "print_bank_account_id": account["id"],
	}, http.StatusOK)

	got := do("manager", http.MethodGet, "document-settings", nil, http.StatusOK)
	require.EqualValues(t, 1, got["version"])
	require.Equal(t, signature, got["signature_file_id"])
	printed, _ := got["print_bank_account"].(map[string]any)
	require.Equal(t, "****5678", printed["account_number_masked"])
}
