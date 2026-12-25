//go:build integration

// The People component test (ADR 0062): the real application and repositories behind the real routes
// and permission gates, with the reporting tree faked. The rules are proven in the domain packages,
// the SQL in adapters.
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

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/people/ports"
	"github.com/leadkart/leadkart-go/internal/people/service"
)

var sharedPG *pgtest.Container //nolint:gochecknoglobals // testcontainers pattern, one per test binary

func TestMain(m *testing.M) {
	for _, s := range ports.ListSpecs() {
		if err := listquery.Seal(s); err != nil {
			panic(err)
		}
	}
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

// reports is the reporting tree: who is under whom.
type reports map[string][]string

func (r reports) Subtree(_ context.Context, _ tenancy.ID, root string) ([]hierarchy.Node, error) {
	nodes := []hierarchy.Node{{ID: root}}
	for _, id := range r[root] {
		nodes = append(nodes, hierarchy.Node{ID: id, Depth: 1})
	}
	return nodes, nil
}

type call func(token, method, path, body string, want int) map[string]any

// serve builds the module's application and serves its routes for one company: an owner, a rep, the
// rep's manager and a peer.
func serve(t *testing.T) (call, string) {
	t.Helper()
	pool := sharedPG.Pool(t)
	company, rep, manager := uuid.NewString(), uuid.NewString(), uuid.NewString()
	p := permission.IdentityPermissions
	claims := func(member string, perms ...string) *jwt.Claims {
		c := &jwt.Claims{
			TenantID: company, TenantSlug: "acme", MembershipID: member,
			SecurityStamp: "stamp", FamilyID: uuid.NewString(), Permissions: perms,
		}
		c.Subject = uuid.NewString()
		return c
	}
	verifier := tokens{
		"owner":   claims(uuid.NewString(), p.Meta.TenantAdmin),
		"rep":     claims(rep, p.People.Attendance.Record),
		"manager": claims(manager, p.People.Attendance.ReadTeam),
		"peer":    claims(uuid.NewString(), p.People.Attendance.Record),
	}
	application := service.NewApplication(pool, pg.NewTransactor(pool), service.Neighbours{
		Team: reports{manager: {rep}},
		Now:  func() time.Time { return time.Date(2027, 1, 4, 5, 0, 0, 0, time.UTC) },
	})
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), application, verifier, freshStamps{})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return func(token, method, path, body string, want int) map[string]any {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+"/api/v1/people/"+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		raw, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.Equalf(t, want, res.StatusCode, "%s %s: %s", method, path, raw)
		out := map[string]any{}
		if len(raw) > 0 {
			require.NoError(t, json.Unmarshal(raw, &out))
		}
		return out
	}, rep
}

func TestComponent_WorkdayRulesAndHolidays_AreChangedOnlyByWhoConfigures(t *testing.T) {
	t.Parallel()
	do, _ := serve(t)

	const rules = `{"expected_version":0,"late_grace_minutes":20}`
	do("rep", http.MethodPatch, "workday-rules", rules, http.StatusForbidden)
	require.EqualValues(t, 1, do("owner", http.MethodPatch, "workday-rules", rules, http.StatusOK)["version"])
	require.Equal(t, ports.ErrCodeVersionConflict, do("owner", http.MethodPatch, "workday-rules", rules, http.StatusConflict)["error"])
	require.EqualValues(t, 20, do("rep", http.MethodGet, "workday-rules", "", http.StatusOK)["late_grace_minutes"])

	const day = `{"on_date":"2027-01-26","name":"Republic Day","kind":"public"}`
	do("rep", http.MethodPost, "holidays", day, http.StatusForbidden)
	one := "holidays/" + do("owner", http.MethodPost, "holidays", day, http.StatusCreated)["id"].(string)
	require.Equal(t, ports.ErrCodeHolidayDateTaken, do("owner", http.MethodPost, "holidays", day, http.StatusConflict)["error"])
	do("owner", http.MethodPatch, one, `{"name":"Gantantra Diwas"}`, http.StatusNoContent)
	do("owner", http.MethodPost, one+"/deactivate", `{"reason":"moved"}`, http.StatusNoContent)
	do("owner", http.MethodPost, one+"/reactivate", "", http.StatusNoContent)
	require.Len(t, do("rep", http.MethodGet, "holidays?year=2027", "", http.StatusOK)["items"], 1)
	require.Equal(t, ports.ErrCodeHolidayNotFound,
		do("owner", http.MethodPatch, "holidays/"+uuid.NewString(), `{"name":"x"}`, http.StatusNotFound)["error"])
}

func TestComponent_AttendanceDay_IsReadByItsMemberAndThoseAboveThem(t *testing.T) {
	t.Parallel()
	do, rep := serve(t)

	refused := func(path, code string) {
		t.Helper()
		require.Equal(t, code, do("rep", http.MethodPost, path, `{}`, http.StatusConflict)["error"])
	}
	refused("attendance-day-ends", ports.ErrCodeDayNotStarted)
	require.Equal(t, "working", do("rep", http.MethodPost, "attendance-day-starts", `{"note":"field"}`, http.StatusOK)["state"])
	refused("attendance-day-starts", ports.ErrCodeDayAlreadyStarted)

	days := do("rep", http.MethodGet, "attendance-days", "", http.StatusOK)["items"].([]any)
	require.Len(t, days, 1)
	one := "attendance-days/" + days[0].(map[string]any)["id"].(string)
	of := "attendance-days?member=" + rep
	for _, reader := range []string{"owner", "manager"} {
		require.Equal(t, "field", do(reader, http.MethodGet, one, "", http.StatusOK)["start_note"])
		require.Len(t, do(reader, http.MethodGet, of, "", http.StatusOK)["items"], 1)
	}
	do("peer", http.MethodGet, one, "", http.StatusNotFound)
	do("peer", http.MethodGet, of, "", http.StatusNotFound)
	do("manager", http.MethodPost, "attendance-day-starts", `{}`, http.StatusForbidden)

	require.Equal(t, "ended", do("rep", http.MethodPost, "attendance-day-ends", `{}`, http.StatusOK)["state"])
	refused("attendance-day-ends", ports.ErrCodeDayAlreadyEnded)
}
