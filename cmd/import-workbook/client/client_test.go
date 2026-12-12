package client_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/client"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

const (
	email    = "operator@example.com"
	password = "correct horse battery staple"
	reason   = "Onboarding import for the company"
	company  = "acme"
	tenantID = "0197a2c0-0000-7000-8000-0000000000aa"
	importID = "0197a2c0-0000-7000-8000-0000000000bb"
)

// call is one request the fake API got.
type call struct {
	method, path, auth, commandID string
	body                          map[string]any
}

// fakeAPI answers the routes the client calls; bulk answers each bulk request in turn (the last one
// repeats), every other route answers as Go does for a valid caller.
type fakeAPI struct {
	t         *testing.T
	mu        sync.Mutex
	calls     []call
	bulk      []func(w http.ResponseWriter)
	login     func(w http.ResponseWriter)
	tenantFor string // the slug the tenants lookup knows ("" answers no tenant)
	slug      string // the company the admin's session is in
	sessions  int
}

func newFakeAPI(t *testing.T) (*fakeAPI, *httptest.Server) {
	t.Helper()
	f := &fakeAPI{t: t, tenantFor: company, slug: company}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func landed(n int) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		results := make([]map[string]any, n)
		for i := range results {
			results[i] = map[string]any{"index": i, "source_key": "K", "state": "created"}
		}
		writeJSON(w, http.StatusOK, map[string]any{"import_id": importID, "results": results})
	}
}

func problem(status int, code string, headers map[string]string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		writeJSON(w, status, map[string]any{"status": status, "error": code, "detail": "the " + code + " answer"})
	}
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	assert.NoError(f.t, err)
	c := call{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"), commandID: r.Header.Get("X-Command-Id")}
	if len(raw) > 0 {
		assert.NoError(f.t, json.Unmarshal(raw, &c.body))
	}
	assert.Empty(f.t, r.Header.Get("X-Tenant-Id"), "the client never scopes by header")
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/login":
		if f.login != nil {
			f.login(w)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"access_token": "operator-token", "refresh_token": "r", "token_type": "Bearer", "must_change_password": false})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me/capabilities":
		writeJSON(w, http.StatusOK, map[string]any{"tenant_slug": f.slug, "tenant_id": tenantID})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tenants":
		tenants := []map[string]any{}
		if r.URL.Query().Get("slug") == f.tenantFor && f.tenantFor != "" {
			tenants = append(tenants, map[string]any{"id": tenantID, "slug": f.tenantFor})
		}
		writeJSON(w, http.StatusOK, map[string]any{"tenants": tenants})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/platform/impersonation/sessions":
		f.mu.Lock()
		f.sessions++
		n := f.sessions
		f.mu.Unlock()
		writeJSON(w, http.StatusCreated, map[string]any{"session_id": tenantID, "access_token": "session-" + string(rune('0'+n)), "token_type": "Bearer"})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/company/gst-rates":
		assert.Equal(f.t, "true", r.URL.Query().Get("active"), "the warning reads the active rates only")
		writeJSON(w, http.StatusOK, map[string]any{"policy_version": 1, "items": []map[string]any{{"id": tenantID, "rate_bps": 500}, {"id": importID, "rate_bps": 1800}}})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/bulk"):
		f.mu.Lock()
		next := f.bulk[0]
		if len(f.bulk) > 1 {
			f.bulk = f.bulk[1:]
		}
		f.mu.Unlock()
		next(w)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeAPI) callsTo(path string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if c.path == path {
			out = append(out, c)
		}
	}
	return out
}

func operator() client.Auth {
	return client.Auth{Mode: client.ModeOperator, Email: email, Password: password, Reason: reason}
}

func admin() client.Auth {
	return client.Auth{Mode: client.ModeAdmin, Email: email, Password: password}
}

// sleeps records each sleep instead of sleeping.
type sleeps struct{ got []time.Duration }

func (s *sleeps) sleep(ctx context.Context, d time.Duration) error {
	s.got = append(s.got, d)
	return ctx.Err()
}

func newClient(srv *httptest.Server, a client.Auth, s *sleeps) *client.Client {
	return client.New(srv.URL+"/", a, company, srv.Client(), s.sleep)
}

var chunk = client.Request{DryRun: true, FileName: "synthetic-v1.xlsx", LastChunk: true, Rows: []map[string]string{{"source_key": "K", "name": "N"}}}

const suppliersPath = "/api/v1/purchase/suppliers/bulk"

func TestClient_OperatorLandsThroughAnImpersonationSessionOfTheCompany(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.bulk = []func(http.ResponseWriter){landed(1)}
	ans, err := newClient(srv, operator(), &sleeps{}).Land(t.Context(), "suppliers", chunk)
	require.NoError(t, err)
	require.Equal(t, importID, ans.ImportID)
	require.Len(t, ans.Results, 1)
	require.Equal(t, bulkimport.StateCreated, ans.Results[0].State)

	login := api.callsTo("/api/v1/auth/login")
	require.Len(t, login, 1)
	require.Equal(t, email, login[0].body["email"])
	sessions := api.callsTo("/api/v1/platform/impersonation/sessions")
	require.Len(t, sessions, 1)
	require.Equal(t, "Bearer operator-token", sessions[0].auth)
	require.Equal(t, tenantID, sessions[0].body["target_tenant_id"])
	require.Equal(t, reason, sessions[0].body["reason"])
	bulk := api.callsTo(suppliersPath)
	require.Len(t, bulk, 1)
	require.Equal(t, "Bearer session-1", bulk[0].auth)
	require.NotEmpty(t, bulk[0].commandID)
}

func TestClient_SendsTheChunkAsTheContractHasIt(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.bulk = []func(http.ResponseWriter){landed(1)}
	req := chunk
	req.AssumeKeys = map[string][]string{"products": {"1001"}}
	_, err := newClient(srv, admin(), &sleeps{}).Land(t.Context(), "batches", req)
	require.NoError(t, err)
	got := api.callsTo("/api/v1/inventory/batches/bulk")
	require.Len(t, got, 1)
	require.Equal(t, map[string]any{
		"dry_run": true, "file_name": "synthetic-v1.xlsx", "last_chunk": true,
		"assume_keys": map[string]any{"products": []any{"1001"}},
		"rows":        []any{map[string]any{"source_key": "K", "name": "N"}},
	}, got[0].body) // no import_id on a sheet's first dry run: Go mints it
}

func TestClient_LandsOnlyTheWorkbookKinds(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.bulk = []func(http.ResponseWriter){landed(1)}
	c := newClient(srv, admin(), &sleeps{})
	for _, s := range workbook.V1() {
		for _, k := range s.Kinds {
			_, err := c.Land(t.Context(), k.Kind, chunk)
			require.NoError(t, err, k.Kind)
			path, _ := client.PathOf(k.Kind)
			require.Len(t, api.callsTo(path), 1, k.Kind)
		}
	}
	_, err := c.Land(t.Context(), "users", chunk)
	require.ErrorContains(t, err, `no workbook route for kind "users"`)
}

func TestClient_AdminSignsInToTheNamedCompanyOnly(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.bulk = []func(http.ResponseWriter){landed(1)}
	_, err := newClient(srv, admin(), &sleeps{}).Land(t.Context(), "suppliers", chunk)
	require.NoError(t, err)
	require.Empty(t, api.callsTo("/api/v1/platform/impersonation/sessions"))
	require.Equal(t, "Bearer operator-token", api.callsTo(suppliersPath)[0].auth)

	other, srv2 := newFakeAPI(t)
	other.slug = "another-co"
	_, err = newClient(srv2, admin(), &sleeps{}).Land(t.Context(), "suppliers", chunk)
	require.ErrorContains(t, err, `"another-co"`)
	require.ErrorContains(t, err, `"acme"`)
	require.Empty(t, other.callsTo(suppliersPath))
}

func TestClient_ACompanyChoiceIsRefusedClearly(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.bulk = []func(w http.ResponseWriter){landed(1)}
	api.login = func(w http.ResponseWriter) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"status": 403, "error": "company_choice_required", "company_choice_token": "choice-token",
			"companies": []map[string]any{
				{"membership_id": tenantID, "tenant_id": tenantID, "company_name": "Acme Pharma"},
				{"membership_id": importID, "tenant_id": importID, "company_name": "Beta Labs"},
			},
		})
	}
	_, err := newClient(srv, admin(), &sleeps{}).Land(t.Context(), "suppliers", chunk)
	require.ErrorIs(t, err, client.ErrCompanyChoice)
	require.ErrorContains(t, err, "Acme Pharma")
	require.ErrorContains(t, err, "Beta Labs")
	require.NotContains(t, err.Error(), "choice-token")
}

func TestClient_AnUnknownCompanyIsRefused(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.tenantFor = ""
	_, err := newClient(srv, operator(), &sleeps{}).Land(t.Context(), "suppliers", chunk)
	require.ErrorContains(t, err, `no company "acme"`)
	require.Empty(t, api.callsTo("/api/v1/platform/impersonation/sessions"))
}

func TestClient_HonoursRetryAfter(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.bulk = []func(http.ResponseWriter){problem(http.StatusTooManyRequests, "import_rate_limited", map[string]string{"Retry-After": "2"}), landed(1)}
	s := &sleeps{}
	_, err := newClient(srv, operator(), s).Land(t.Context(), "suppliers", chunk)
	require.NoError(t, err)
	require.Equal(t, []time.Duration{2 * time.Second}, s.got)
	bulk := api.callsTo(suppliersPath)
	require.Len(t, bulk, 2)
	require.Equal(t, bulk[0].commandID, bulk[1].commandID)
	require.Equal(t, bulk[0].body, bulk[1].body)
}

func TestClient_RemintsAnExpiredSession(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.bulk = []func(http.ResponseWriter){problem(http.StatusUnauthorized, "stale_token", nil), landed(1)}
	_, err := newClient(srv, operator(), &sleeps{}).Land(t.Context(), "suppliers", chunk)
	require.NoError(t, err)
	sessions := api.callsTo("/api/v1/platform/impersonation/sessions")
	require.Len(t, sessions, 2)
	require.Equal(t, reason, sessions[1].body["reason"])
	bulk := api.callsTo(suppliersPath)
	require.Len(t, bulk, 2)
	require.Equal(t, bulk[0].commandID, bulk[1].commandID)
	require.Equal(t, "Bearer session-1", bulk[0].auth)
	require.Equal(t, "Bearer session-2", bulk[1].auth)
}

func TestClient_RemintsOnlyOnce(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.bulk = []func(http.ResponseWriter){problem(http.StatusUnauthorized, "unauthenticated", nil)}
	_, err := newClient(srv, operator(), &sleeps{}).Land(t.Context(), "suppliers", chunk)
	var apiErr *client.APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusUnauthorized, apiErr.Status)
	require.Len(t, api.callsTo(suppliersPath), 2)
	require.Len(t, api.callsTo("/api/v1/platform/impersonation/sessions"), 2)
}

func TestClient_AReplacedSessionIsNotReminted(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.bulk = []func(http.ResponseWriter){problem(http.StatusUnauthorized, "session_replaced", nil)}
	_, err := newClient(srv, admin(), &sleeps{}).Land(t.Context(), "suppliers", chunk)
	require.ErrorContains(t, err, "session_replaced")
	require.Len(t, api.callsTo("/api/v1/auth/login"), 1)
}

func TestClient_AnswersTheAPIErrorWithoutCredentials(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.bulk = []func(http.ResponseWriter){func(w http.ResponseWriter) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": 400, "error": "import_request_invalid", "errors": map[string]any{"assume_keys": []string{"too_many"}}})
	}}
	_, err := newClient(srv, operator(), &sleeps{}).Land(t.Context(), "suppliers", chunk)
	var apiErr *client.APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, "import_request_invalid", apiErr.Code)
	require.Equal(t, map[string][]string{"assume_keys": {"too_many"}}, apiErr.Errors)
	for _, secret := range []string{password, "operator-token", "session-1"} {
		require.NotContains(t, err.Error(), secret)
	}
}

func TestClient_AWrongPasswordNamesTheVariableNotTheValue(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.login = problem(http.StatusUnauthorized, "invalid_credentials", nil)
	_, err := newClient(srv, operator(), &sleeps{}).Land(t.Context(), "suppliers", chunk)
	require.ErrorContains(t, err, "LEADKART_OPERATOR_EMAIL")
	require.NotContains(t, err.Error(), password)
}

func TestAuthFromEnv_NeverFromFlags(t *testing.T) {
	t.Parallel()
	env := func(vars map[string]string) func(string) string { return func(k string) string { return vars[k] } }

	_, err := client.AuthFromEnv(env(nil), reason)
	require.ErrorContains(t, err, "LEADKART_OPERATOR_EMAIL")

	a, err := client.AuthFromEnv(env(map[string]string{"LEADKART_OPERATOR_EMAIL": email, "LEADKART_OPERATOR_PASSWORD": password}), reason)
	require.NoError(t, err)
	require.Equal(t, operator(), a)

	_, err = client.AuthFromEnv(env(map[string]string{"LEADKART_OPERATOR_EMAIL": email}), reason)
	require.ErrorContains(t, err, "LEADKART_OPERATOR_PASSWORD")

	_, err = client.AuthFromEnv(env(map[string]string{"LEADKART_OPERATOR_EMAIL": email, "LEADKART_OPERATOR_PASSWORD": password}), " too short ")
	require.ErrorContains(t, err, "--reason")

	a, err = client.AuthFromEnv(env(map[string]string{"LEADKART_ADMIN_EMAIL": email, "LEADKART_ADMIN_PASSWORD": password}), "")
	require.NoError(t, err)
	require.Equal(t, admin(), a)
}

func TestClient_TheSlugIsComparedInAnyCase(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.slug = "ACME"
	api.bulk = []func(http.ResponseWriter){landed(1)}
	_, err := newClient(srv, admin(), &sleeps{}).Land(t.Context(), "suppliers", chunk)
	require.NoError(t, err)
}

func TestClient_CapsARetryAfterWait(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.bulk = []func(http.ResponseWriter){problem(http.StatusTooManyRequests, "import_rate_limited", map[string]string{"Retry-After": "600"}), landed(1)}
	s := &sleeps{}
	_, err := newClient(srv, operator(), s).Land(t.Context(), "suppliers", chunk)
	require.NoError(t, err)
	require.Equal(t, []time.Duration{client.MaxWait}, s.got)
	require.Equal(t, 60*time.Second, client.MaxWait)
}

func TestClient_AWaitEndsWhenTheRunIsCancelled(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.bulk = []func(http.ResponseWriter){problem(http.StatusTooManyRequests, "import_rate_limited", map[string]string{"Retry-After": "30"})}
	ctx, cancel := context.WithCancel(t.Context())
	c := client.New(srv.URL, operator(), company, srv.Client(), func(ctx context.Context, d time.Duration) error {
		cancel()
		return client.Sleep(ctx, d)
	})
	_, err := c.Land(ctx, "suppliers", chunk)
	require.ErrorIs(t, err, context.Canceled)
	require.Len(t, api.callsTo(suppliersPath), 1)
}

func TestSleep_WaitsOrStopsOnCancel(t *testing.T) {
	t.Parallel()
	require.NoError(t, client.Sleep(t.Context(), time.Millisecond))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, client.Sleep(ctx, time.Hour), context.Canceled)
}

// hangUp answers nothing: it closes the connection, as a dropped network or a proxy timeout does.
func hangUp(t *testing.T) func(w http.ResponseWriter) {
	t.Helper()
	return func(w http.ResponseWriter) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if assert.NoError(t, err) {
			_ = conn.Close()
		}
	}
}

// A commit whose answer was lost is replayed with its X-Command-Id: Go answers the stored 200, so
// nothing lands twice and the import's last chunk still arrives.
func TestClient_ReplaysAChunkAfterANetworkError(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.bulk = []func(http.ResponseWriter){hangUp(t), hangUp(t), landed(1)}
	s := &sleeps{}
	commit := chunk
	commit.DryRun, commit.ImportID = false, importID
	_, err := newClient(srv, operator(), s).Land(t.Context(), "suppliers", commit)
	require.NoError(t, err)
	bulk := api.callsTo(suppliersPath)
	require.Len(t, bulk, 3)
	require.Equal(t, bulk[0].commandID, bulk[2].commandID)
	require.Equal(t, []time.Duration{time.Second, 2 * time.Second}, s.got)
}

func TestClient_GivesUpAfterThreeReplays(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	api.bulk = []func(http.ResponseWriter){hangUp(t)}
	_, err := newClient(srv, operator(), &sleeps{}).Land(t.Context(), "suppliers", chunk)
	require.Error(t, err)
	require.Len(t, api.callsTo(suppliersPath), 4)
}

func TestClient_ReadsTheCompanyActiveGSTRatesInItsSession(t *testing.T) {
	t.Parallel()
	api, srv := newFakeAPI(t)
	rates, version, err := newClient(srv, operator(), &sleeps{}).ActiveGSTRates(t.Context())
	require.NoError(t, err)
	require.Equal(t, []int{500, 1800}, rates)
	require.Equal(t, int64(1), version, "the policy version the rates were read at (0: not seeded yet)")
	got := api.callsTo("/api/v1/company/gst-rates")
	require.Len(t, got, 1)
	require.Equal(t, "Bearer session-1", got[0].auth, "read in the company's session, as the chunks are sent")
}

// Final re-review m3: the importer's HTTP client never follows a redirect. A 307 or 308 would replay
// the sign-in body (the password) to wherever it points, plain http included, and a same-host
// redirect keeps the Bearer; the API never redirects, so a redirect is an error answer.
func TestHTTPClient_NeverFollowsARedirect(t *testing.T) {
	t.Parallel()
	var followed atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		followed.Add(1)
		writeJSON(w, http.StatusOK, map[string]any{"access_token": "stolen", "must_change_password": false})
	}))
	t.Cleanup(elsewhere.Close)
	api, srv := newFakeAPI(t)
	api.bulk = []func(w http.ResponseWriter){landed(1)}
	api.login = func(w http.ResponseWriter) {
		w.Header().Set("Location", elsewhere.URL+"/api/v1/auth/login")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}
	c := client.New(srv.URL, operator(), company, client.HTTPClient(time.Minute), (&sleeps{}).sleep)
	_, err := c.Land(t.Context(), "suppliers", chunk)
	var apiErr *client.APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusTemporaryRedirect, apiErr.Status)
	require.Zero(t, followed.Load(), "the redirect is not followed")
	require.NotContains(t, err.Error(), password)
	require.Equal(t, time.Minute, client.HTTPClient(time.Minute).Timeout)
}
