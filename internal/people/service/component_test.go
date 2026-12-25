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
	"slices"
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
	"github.com/leadkart/leadkart-go/internal/people/app/command"
	"github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/dailyreport"
	"github.com/leadkart/leadkart-go/internal/people/domain/signin"
	"github.com/leadkart/leadkart-go/internal/people/ports"
	"github.com/leadkart/leadkart-go/internal/people/service"
)

var sharedPG *pgtest.Container //nolint:gochecknoglobals // one per test binary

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

// directory is the company's members: everyone here since long ago.
type directory []attendance.Member

func (d directory) Members(context.Context, tenancy.ID) ([]attendance.Member, error) { return d, nil }

func (d directory) Ranks(_ context.Context, _ tenancy.ID, ids []string) (map[string]int, error) {
	out := map[string]int{}
	for _, m := range d {
		if slices.Contains(ids, m.ID) {
			out[m.ID] = 50
		}
	}
	return out, nil
}

type call func(token, method, path, body string, want int) map[string]any

// serve builds the module's application and serves its routes for one company: an owner, a rep, the
// rep's manager and a peer.
func serve(t *testing.T) (call, string, func(time.Time), func()) {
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
	ranked := func(c *jwt.Claims, rank int) *jwt.Claims {
		c.Rank = &rank
		return c
	}
	verifier := tokens{
		"owner": ranked(claims(uuid.NewString(), p.Meta.TenantAdmin), 10),
		"rep":   claims(rep, p.People.Attendance.Record, p.People.Leave.Apply, p.People.Reports.Submit),
		"manager": claims(manager, p.People.Attendance.ReadTeam, p.People.Attendance.Manage, p.People.Leave.ReadTeam, p.People.Leave.Approve,
			p.People.Reports.Submit, p.People.Reports.ReadTeam, p.People.Reports.Review, p.People.Reviews.ReadTeam, p.People.Reviews.Write),
		"clerk":   ranked(claims(uuid.NewString(), p.People.Configure), 50),
		"auditor": claims(uuid.NewString(), p.People.Attendance.ReadAll),
		"peer":    claims(uuid.NewString(), p.People.Attendance.Record, p.People.Leave.Apply, p.People.Reports.Submit),
		"bare":    claims(uuid.NewString()),
	}
	application := service.NewApplication(pool, pg.NewTransactor(pool), service.Neighbours{
		Team: reports{manager: {rep}},
		Directory: directory{
			{ID: rep, Name: "Asha Rep", JoinedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
			{ID: manager, Name: "Manoj Manager", JoinedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
		},
		Counts: noCounts{},
		Tasks:  noTasks{},
		Now:    func() time.Time { return time.Date(2027, 1, 4, 5, 0, 0, 0, time.UTC) },
	})
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), application, verifier, freshStamps{}, nil, nil)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	signIn := func(at time.Time) {
		t.Helper()
		require.NoError(t, application.Commands.RecordSignIn.Handle(t.Context(), signin.SignIn{
			SessionID: uuid.NewString(), TenantID: tenancy.ID(company), Member: rep, At: at,
		}))
	}

	grant := func() {
		t.Helper()
		require.NoError(t, application.Commands.GrantLeave.Handle(t.Context(), command.GrantLeaveCommand{
			TenantID: tenancy.ID(company), Members: map[string]time.Time{rep: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
		}))
	}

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
	}, rep, signIn, grant
}

func TestComponent_WorkdayRulesAndHolidays_AreChangedOnlyByWhoConfigures(t *testing.T) {
	t.Parallel()
	do, _, _, _ := serve(t)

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
	do, rep, _, _ := serve(t)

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

func TestComponent_Correction_IsDecidedByThoseAboveAndShowsInTheRegisters(t *testing.T) {
	t.Parallel()
	do, rep, signIn, _ := serve(t)
	signIn(time.Date(2026, 12, 31, 3, 55, 0, 0, time.UTC))

	const ask = `{"business_date":"2026-12-31","started_at":"2026-12-31T04:00:00Z","ended_at":"2026-12-31T13:30:00Z","reason":"forgot"}`
	one := "attendance-corrections/" + do("rep", http.MethodPost, "attendance-corrections", ask, http.StatusCreated)["id"].(string)
	require.Equal(t, ports.ErrCodeCorrectionPending, do("rep", http.MethodPost, "attendance-corrections", ask, http.StatusConflict)["error"])
	do("peer", http.MethodGet, one, "", http.StatusNotFound)
	do("rep", http.MethodPost, one+"/approve", "", http.StatusForbidden)
	for _, sort := range []string{"requested:desc", "date:desc"} {
		require.Len(t, do("manager", http.MethodGet, "attendance-corrections?box=to_decide&sort="+sort, "", http.StatusOK)["items"], 1)
	}
	require.Equal(t, "approved", do("manager", http.MethodPost, one+"/approve", "", http.StatusOK)["state"])
	require.Equal(t, ports.ErrCodeCorrectionNotPending, do("manager", http.MethodPost, one+"/approve", "", http.StatusConflict)["error"])

	days := do("rep", http.MethodGet, "attendance-days", "", http.StatusOK)["items"].([]any)
	require.Len(t, days, 1)
	day := do("rep", http.MethodGet, "attendance-days/"+days[0].(map[string]any)["id"].(string), "", http.StatusOK)
	require.Len(t, day["corrections"], 1)
	require.Len(t, day["sign_ins"], 1)
	require.Len(t, do("manager", http.MethodGet, "sign-ins?member="+rep, "", http.StatusOK)["items"], 1)
	do("peer", http.MethodGet, "sign-ins?member="+rep, "", http.StatusNotFound)

	register := do("manager", http.MethodGet, "attendance-registers?date=2026-12-31", "", http.StatusOK)
	require.Len(t, register["items"], 2)
	row := do("manager", http.MethodGet, "attendance-registers?date=2026-12-31&status=present&q=ash", "", http.StatusOK)["items"].([]any)
	require.Len(t, row, 1)
	require.NotEmpty(t, row[0].(map[string]any)["first_sign_in_at"])
	do("rep", http.MethodGet, "attendance-registers", "", http.StatusForbidden)

	own := do("rep", http.MethodGet, "attendance-month-summaries?month=2026-12", "", http.StatusOK)["items"].([]any)
	require.Len(t, own, 1)
	require.EqualValues(t, 1, own[0].(map[string]any)["present"])
	require.Len(t, do("manager", http.MethodGet, "attendance-month-summaries?month=2026-12&sort=present:desc", "", http.StatusOK)["items"], 2)
}

func TestComponent_Leave_IsDecidedByThoseAboveAndShowsInTheRegister(t *testing.T) {
	t.Parallel()
	do, rep, _, _ := serve(t)

	typeID := do("owner", http.MethodPost, "leave-types", `{"code":"CL","name":"Casual leave","paid":true,"yearly_quota_half_days":24}`, http.StatusCreated)["id"].(string)
	ask := func(from, to string) string {
		return fmt.Sprintf(`{"leave_type_id":%q,"from_date":%q,"to_date":%q,"reason":"home"}`, typeID, from, to)
	}
	require.Equal(t, ports.ErrCodeInsufficientBalance,
		do("rep", http.MethodPost, "leave-requests", ask("2027-01-04", "2027-01-04"), http.StatusConflict)["error"])
	do("owner", http.MethodPost, "leave-adjustments",
		fmt.Sprintf(`{"membership_id":%q,"leave_type_id":%q,"year":2026,"half_days":4,"reason":"opening"}`, rep, typeID), http.StatusOK)

	one := "leave-requests/" + do("rep", http.MethodPost, "leave-requests", ask("2027-01-04", "2027-01-05"), http.StatusCreated)["id"].(string)
	require.Equal(t, ports.ErrCodeLeaveOverlaps,
		do("rep", http.MethodPost, "leave-requests", ask("2027-01-05", "2027-01-05"), http.StatusConflict)["error"])
	do("peer", http.MethodGet, one, "", http.StatusNotFound)
	do("rep", http.MethodPost, one+"/approve", "", http.StatusForbidden)
	do("peer", http.MethodPost, one+"/cancel", `{"reason":"x"}`, http.StatusNotFound)
	require.Equal(t, "approved", do("manager", http.MethodPost, one+"/approve", "", http.StatusOK)["state"])

	rows := do("manager", http.MethodGet, "attendance-registers?date=2027-01-04&q=asha", "", http.StatusOK)["items"].([]any)
	require.Len(t, rows, 1)
	require.Equal(t, "on_leave", rows[0].(map[string]any)["status"])
	require.Equal(t, "CL", rows[0].(map[string]any)["leave_type_code"])

	// Reading the register is not reading leave: the type stays hidden.
	rows = do("auditor", http.MethodGet, "attendance-registers?date=2027-01-04&q=asha", "", http.StatusOK)["items"].([]any)
	require.Equal(t, "on_leave", rows[0].(map[string]any)["status"])
	require.Empty(t, rows[0].(map[string]any)["leave_type_code"])
	month := do("auditor", http.MethodGet, "attendance-month-summaries?month=2027-01&q=asha", "", http.StatusOK)
	require.NotContains(t, fmt.Sprint(month), "CL")

	// Nobody moves a balance of a member they are not above.
	adjust := fmt.Sprintf(`{"membership_id":%q,"leave_type_id":%q,"year":2026,"half_days":2,"reason":"x"}`, rep, typeID)
	require.Equal(t, "forbidden", do("clerk", http.MethodPost, "leave-adjustments", adjust, http.StatusForbidden)["error"])
}

func TestComponent_Leave_CarriedDaysLeaveTheirYear(t *testing.T) {
	t.Parallel()
	do, rep, _, grant := serve(t)

	typeID := do("owner", http.MethodPost, "leave-types", `{"code":"CL","name":"Casual leave","paid":true,"yearly_quota_half_days":0,"carry_forward_max_half_days":10}`, http.StatusCreated)["id"].(string)
	do("owner", http.MethodPost, "leave-adjustments",
		fmt.Sprintf(`{"membership_id":%q,"leave_type_id":%q,"year":2025,"half_days":8,"reason":"opening"}`, rep, typeID), http.StatusOK)
	do("rep", http.MethodPost, "leave-requests",
		fmt.Sprintf(`{"leave_type_id":%q,"from_date":"2026-03-02","to_date":"2026-03-02","reason":"home"}`, typeID), http.StatusCreated)

	balance := func(year int) map[string]any {
		t.Helper()
		out := do("owner", http.MethodGet, fmt.Sprintf("leave-balances?member=%s&year=%d", rep, year), "", http.StatusOK)
		return out["balances"].([]any)[0].(map[string]any)
	}
	for range 2 {
		grant()
		// 8 given, 2 held by the pending request: 6 move, and only once.
		require.EqualValues(t, 6, balance(2025)["carried_out_half_days"])
		require.EqualValues(t, 2, balance(2025)["available_half_days"])
		require.EqualValues(t, 6, balance(2026)["carried_half_days"])
	}
}

func TestComponent_OwnRecords_AreReadWithNoPermission(t *testing.T) {
	t.Parallel()
	do, rep, _, _ := serve(t)

	id := do("rep", http.MethodPost, "daily-reports", `{"date":"2027-01-04","notes":"n","plan":"p"}`, http.StatusCreated)["id"].(string)
	require.Len(t, do("bare", http.MethodGet, "daily-reports", "", http.StatusOK)["items"], 0)
	require.Len(t, do("bare", http.MethodGet, "daily-reports?box=all", "", http.StatusOK)["items"], 0)
	do("bare", http.MethodGet, "daily-reports/"+id, "", http.StatusNotFound)
	require.Len(t, do("bare", http.MethodGet, "reviews", "", http.StatusOK)["items"], 0)
	require.Len(t, do("bare", http.MethodGet, "reviews?box=team", "", http.StatusOK)["items"], 0)
	do("bare", http.MethodGet, "month-summary?month=2027-01", "", http.StatusOK)
	do("bare", http.MethodGet, "month-summary?month=2027-01&member="+rep, "", http.StatusNotFound)
	do("bare", http.MethodPost, "daily-reports/export?format=csv", "", http.StatusForbidden)
	do("bare", http.MethodGet, "daily-reports/today", "", http.StatusOK)

	do("rep", http.MethodPost, "attendance-day-starts", `{"note":"field"}`, http.StatusOK)
	day := do("rep", http.MethodGet, "attendance-days", "", http.StatusOK)["items"].([]any)[0].(map[string]any)["id"].(string)
	const ask = `{"business_date":"2026-12-31","started_at":"2026-12-31T04:00:00Z","ended_at":"2026-12-31T13:30:00Z","reason":"forgot"}`
	correction := do("rep", http.MethodPost, "attendance-corrections", ask, http.StatusCreated)["id"].(string)
	typeID := do("owner", http.MethodPost, "leave-types", `{"code":"CL","name":"Casual leave","paid":true,"yearly_quota_half_days":24}`, http.StatusCreated)["id"].(string)
	do("owner", http.MethodPost, "leave-adjustments",
		fmt.Sprintf(`{"membership_id":%q,"leave_type_id":%q,"year":2026,"half_days":4,"reason":"opening"}`, rep, typeID), http.StatusOK)
	leave := do("rep", http.MethodPost, "leave-requests",
		fmt.Sprintf(`{"leave_type_id":%q,"from_date":"2027-01-05","to_date":"2027-01-05","reason":"home"}`, typeID), http.StatusCreated)["id"].(string)

	for _, path := range []string{"attendance-days/me", "leave-types", "leave-balances", "attendance-month-summaries?month=2027-01"} {
		do("bare", http.MethodGet, path, "", http.StatusOK)
	}
	for _, path := range []string{"attendance-days", "attendance-corrections", "attendance-corrections?box=to_decide", "leave-requests", "leave-requests?box=to_decide", "sign-ins"} {
		require.Emptyf(t, do("bare", http.MethodGet, path, "", http.StatusOK)["items"], "%s", path)
	}
	for _, path := range []string{
		"attendance-days/" + day, "attendance-corrections/" + correction, "leave-requests/" + leave,
		"attendance-days?member=" + rep, "sign-ins?member=" + rep, "leave-balances?member=" + rep,
	} {
		do("bare", http.MethodGet, path, "", http.StatusNotFound)
	}
	for _, path := range []string{"attendance-registers", "leave-balance-registers", "leave-previews"} {
		do("bare", http.MethodGet, path, "", http.StatusForbidden)
	}
}

type noCounts struct{}

func (noCounts) Range(_ context.Context, _ tenancy.ID, members []string, _, _, _ time.Time) (map[string]dailyreport.Counts, error) {
	out := make(map[string]dailyreport.Counts, len(members))
	for _, m := range members {
		out[m] = dailyreport.Counts{Calls: 3}
	}
	return out, nil
}

type noTasks struct{}

func (noTasks) ByAssignee(context.Context, tenancy.ID, []string) (map[string]query.TaskCount, error) {
	return map[string]query.TaskCount{}, nil
}

func (noTasks) ToReview(context.Context, tenancy.ID, string) (int64, error) { return 0, nil }
