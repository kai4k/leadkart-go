//go:build integration

// The Analytics component test (ADR 0062): the real subscribers, repositories and routes, with the
// reporting tree and Identity's members faked. The counting rules are proven in domain/activity.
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
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/analytics/app/query"
	"github.com/leadkart/leadkart-go/internal/analytics/domain/activitytarget"
	"github.com/leadkart/leadkart-go/internal/analytics/ports"
	"github.com/leadkart/leadkart-go/internal/analytics/service"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	exportsports "github.com/leadkart/leadkart-go/internal/exports/ports"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

var sharedPG *pgtest.Container //nolint:gochecknoglobals // one per test binary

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

type reports map[string][]string

func (r reports) Subtree(_ context.Context, _ tenancy.ID, member string) ([]hierarchy.Node, error) {
	out := []hierarchy.Node{{ID: member}}
	for _, id := range r[member] {
		out = append(out, hierarchy.Node{ID: id, Depth: 1})
	}
	return out, nil
}

type members []activitytarget.Member

func (m members) Members(_ context.Context, _ tenancy.ID, ids []string, all bool) ([]activitytarget.Member, error) {
	if all {
		return m, nil
	}
	return slices.DeleteFunc(slices.Clone(m), func(x activitytarget.Member) bool { return !slices.Contains(ids, x.MembershipID) }), nil
}

// publish hands an event to the handler registered for its type, as the router would.
func publish(t *testing.T, handlers []cqrs.EventHandler, company uuid.UUID, event any) {
	t.Helper()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(company.String()))
	for _, h := range handlers {
		if reflect.TypeOf(h.NewEvent()) == reflect.TypeOf(event) {
			require.NoError(t, h.Handle(ctx, event))
			return
		}
	}
	t.Fatalf("no handler for %T", event)
}

func TestComponent_RepActivity_CountsOnceWhateverTheOrder_AndTargetsFollowReach(t *testing.T) {
	t.Parallel()
	pool, p := sharedPG.Pool(t), permission.IdentityPermissions
	tx := pg.NewTransactor(pool)
	company := uuid.New()
	owner, manager, rep := uuid.NewString(), uuid.NewString(), uuid.New()
	peer := uuid.NewString()

	claims := func(member string, perms ...string) *jwt.Claims {
		c := &jwt.Claims{
			TenantID: company.String(), TenantSlug: "acme", MembershipID: member,
			SecurityStamp: "stamp", FamilyID: uuid.NewString(), Permissions: perms,
		}
		c.Subject = uuid.NewString()
		return c
	}
	verifier := tokens{
		"owner":   claims(owner, p.Meta.TenantAdmin),
		"manager": claims(manager, p.Reports.Performance.ViewTeam, p.Analytics.ActivityTargets.Manage),
		"rep":     claims(rep.String(), p.Reports.Performance.View),
		"peer":    claims(peer, p.Reports.Leaderboard.View),
		"bare":    claims(rep.String()), // holds no reports permission
	}
	application := service.NewApplication(pool, tx, service.Neighbours{
		Team: reports{manager: {rep.String()}},
		Members: members{
			{MembershipID: manager, Name: "Meera", Active: true, Rank: 2},
			{MembershipID: rep.String(), Name: "Ravi", Active: true, ReportsTo: manager, Rank: 1},
			{MembershipID: peer, Name: "Zoya", Active: true, Rank: 1},
		},
		Offset: func(context.Context, tenancy.ID) (int, error) { return 330, nil },
		Sellers: func(_ context.Context, _ tenancy.ID, ids []string) (map[string]bool, error) {
			out := map[string]bool{}
			for _, id := range ids {
				out[id] = true
			}
			return out, nil
		},
		Basis: func(context.Context, tenancy.ID) (string, error) { return "billed", nil },
		SalesTargets: func(_ context.Context, _ tenancy.ID, scope leadscope.Scope, _, _ time.Time) (map[string]query.SalesTarget, error) {
			out := map[string]query.SalesTarget{}
			target := int64(200_00)
			if scope.Allows(rep.String()) {
				out[rep.String()] = query.SalesTarget{Own: &target, Team: &target}
			}
			if scope.Allows(manager) {
				out[manager] = query.SalesTarget{Team: &target}
			}
			return out, nil
		},
		Now: func() time.Time { return time.Date(2027, 1, 20, 5, 0, 0, 0, time.UTC) },
	})

	// two calls in the same days of December and one after them, which a month still running leaves out
	decemberCall := func(d int) any {
		return &crmevents.CrmCallLoggedV1{
			TenantIDClaim: company, CallID: uuid.New(), LeadID: uuid.New(), Outcome: "connected", Connected: true, LoggedByMembershipID: rep,
			OccurredAtUTC: time.Date(2026, 12, d, 6, 0, 0, 0, time.UTC),
		}
	}
	day := func(d int) time.Time { return time.Date(2027, 1, d, 6, 0, 0, 0, time.UTC) }
	lead, order, undone := uuid.New(), uuid.NewString(), uuid.NewString()
	confirmed := func(orderID, request string) *ordersevents.OrderConfirmedV1 {
		return &ordersevents.OrderConfirmedV1{
			TenantIDClaim: company, OrderID: orderID, ReservationRequestID: request, CustomerLeadID: lead.String(),
			SellerMembershipID: rep.String(), GrandTotalPaise: 118_00, ConfirmedAtUTC: day(6),
		}
	}
	events := []any{
		decemberCall(5), decemberCall(6), decemberCall(25),
		&crmevents.CrmCallLoggedV1{
			TenantIDClaim: company, CallID: uuid.New(), LeadID: lead, Outcome: "connected", Connected: true, LoggedByMembershipID: rep, OccurredAtUTC: day(4),
		},
		&ordersevents.QuotationCreatedV1{
			TenantIDClaim: company, QuotationID: uuid.NewString(), CustomerLeadID: lead.String(), CreatedByMembershipID: rep.String(), CreatedAtUTC: day(5),
		},
		confirmed(order, "first"),
		confirmed(undone, "second"),
		&ordersevents.OrderReopenedV1{TenantIDClaim: company, OrderID: undone, ReservationRequestID: "second", ReopenedAtUTC: day(7)},
		&ordersevents.InvoiceIssuedV1{
			TenantIDClaim: company, InvoiceID: uuid.NewString(), OrderID: order, CustomerLeadID: lead.String(), TaxablePaise: 100_00, IssuedAtUTC: day(8),
		},
		&ordersevents.ReceiptRecordedV2{
			TenantIDClaim: company, ReceiptID: uuid.NewString(), OrderID: order, CustomerLeadID: lead.String(), AmountPaise: 50_00,
			ReceivedOn: "2027-01-09", OccurredAtUTC: day(10),
		},
	}
	handlers := service.NewSubscribers(pool, tx)
	// last first, then everything again: the order of arrival and a replay change nothing
	for _, e := range slices.Backward(events) {
		publish(t, handlers, company, e)
	}
	for _, e := range events {
		publish(t, handlers, company, e)
	}

	mux := http.NewServeMux()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ports.AddRoutes(mux, log, application, verifier, freshStamps{}, tablehttp.NewExporter(log, time.Now), exportsports.Requests{})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	do := func(token, method, path, body string, want int) ports.ActivityTargetsResponse {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+"/api/v1/analytics/activity-targets"+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		raw, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.Equalf(t, want, res.StatusCode, "%s %s: %s", method, path, raw)
		var out ports.ActivityTargetsResponse
		if want == http.StatusOK {
			require.NoError(t, json.Unmarshal(raw, &out))
		}
		return out
	}
	row := func(v ports.ActivityTargetsResponse, member string) ports.ActivityTargetsMemberDto {
		t.Helper()
		i := slices.IndexFunc(v.Members, func(m ports.ActivityTargetsMemberDto) bool { return m.MembershipID == member })
		require.GreaterOrEqual(t, i, 0, "no row for %s in %+v", member, v.Members)
		return v.Members[i]
	}

	require.Equal(t, map[string]int64{
		activitytarget.Calls: 1, activitytarget.ConnectedCalls: 1, activitytarget.Quotations: 1,
		activitytarget.Orders: 1, activitytarget.NewCustomers: 1, activitytarget.CollectionsPaise: 50_00,
	}, row(do("owner", http.MethodGet, "?period=2027-01", "", http.StatusOK), rep.String()).Achieved)

	plan := func(member string, version, calls int) string {
		return fmt.Sprintf(`{"plans":[{"membership_id":%q,"version":%d,"targets":{"calls":%d}}]}`, member, version, calls)
	}
	do("rep", http.MethodPut, "/2027-01", plan(peer, 0, 1), http.StatusForbidden)
	do("manager", http.MethodPut, "/2027-01", plan(manager, 0, 1), http.StatusForbidden)
	do("manager", http.MethodPut, "/2027-01", plan(peer, 0, 1), http.StatusNotFound)
	saved := row(do("manager", http.MethodPut, "/2027-01", plan(rep.String(), 0, 40), http.StatusOK), rep.String())
	require.Equal(t, 1, saved.Version)
	require.EqualValues(t, 40, saved.Targets[activitytarget.Calls])
	do("manager", http.MethodPut, "/2027-01", plan(rep.String(), 0, 50), http.StatusConflict)

	quarter := row(do("owner", http.MethodGet, "?period=2026-Q4", "", http.StatusOK), rep.String())
	require.EqualValues(t, 40, quarter.Targets[activitytarget.Calls])
	require.False(t, quarter.CanSet)
	require.Equal(t, []string{rep.String()}, memberIDs(do("rep", http.MethodGet, "?period=2027-01", "", http.StatusOK)))

	get := func(token, path string, want int) map[string]any {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/v1/analytics/"+path, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		raw, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.Equalf(t, want, res.StatusCode, "%s as %s: %s", path, token, raw)
		out := map[string]any{}
		require.NoError(t, json.Unmarshal(raw, &out))
		return out
	}
	ids := func(list any, key string) []string {
		var out []string
		rows, _ := list.([]any)
		for _, r := range rows {
			out = append(out, fmt.Sprint(r.(map[string]any)[key]))
		}
		return out
	}
	const jan = "from=2027-01-01&to=2027-01-31"

	// the manager's team totals are the rep's own, and drilling into the rep answers the same figures
	board := get("manager", "scorecards?"+jan+"&compare=previous_period", http.StatusOK)
	require.Equal(t, []string{manager, rep.String()}, ids(board["nodes"], "membership_id"))
	nodes := board["nodes"].([]any)
	top, below := nodes[0].(map[string]any), nodes[1].(map[string]any)
	require.Equal(t, below["own"], top["team"])
	require.EqualValues(t, 100_00, below["own"].(map[string]any)["sales_paise"])
	// a team row's target, achieved and trend are the team's, and the member's own are named apart
	team, mine := top["team_performance"].(map[string]any), top["own_performance"].(map[string]any)
	require.EqualValues(t, 100_00, team["sales_paise"])
	require.EqualValues(t, 200_00, team["sales_target_paise"])
	require.EqualValues(t, 5000, team["sales_achieved_bps"])
	require.EqualValues(t, 40, team["activity_targets"].(map[string]any)["calls"])
	require.EqualValues(t, 1, team["achieved"].(map[string]any)["calls"])
	require.EqualValues(t, 250, team["achieved_bps"].(map[string]any)["calls"])
	require.EqualValues(t, 0, mine["sales_paise"])
	require.NotContains(t, mine, "sales_target_paise")
	require.Empty(t, mine["activity_targets"])
	require.Equal(t, below["own_performance"].(map[string]any)["trend"], team["trend"])
	require.NotEqual(t, mine["trend"], team["trend"])
	require.EqualValues(t, 1, below["own"].(map[string]any)["calls"])
	require.EqualValues(t, 200_00, below["own_performance"].(map[string]any)["sales_target_paise"])
	drill := get("manager", "scorecards/"+rep.String()+"?"+jan+"&compare=previous_period", http.StatusOK)
	require.Equal(t, below["own"], drill["metrics"])
	require.Equal(t, below["own_performance"], drill["own_performance"])
	require.Equal(t, below["team_performance"], drill["team_performance"])
	require.Nil(t, drill["change_bps"].(map[string]any)["sales_paise"])
	require.EqualValues(t, -5000, drill["change_bps"].(map[string]any)["calls"])
	require.EqualValues(t, 2, top["compare_team"].(map[string]any)["calls"])
	require.Equal(t, "2027-01-20", drill["through"])
	require.Equal(t, map[string]any{"from": "2026-12-01", "to": "2026-12-20"}, drill["compare_period"])
	part := get("manager", "scorecards/"+rep.String()+"?from=2027-01-02&to=2027-01-31", http.StatusOK)
	require.NotContains(t, part, "target_months")
	require.NotContains(t, part["own_performance"], "sales_target_paise")
	require.Empty(t, part["team_performance"].(map[string]any)["activity_targets"])
	require.Len(t, get("owner", "scorecards?"+jan, http.StatusOK)["nodes"], 3)

	// nobody reads beyond their scope, in the tree, the drill, a root or a report
	require.Equal(t, []string{rep.String()}, ids(get("rep", "scorecards?"+jan, http.StatusOK)["nodes"], "membership_id"))
	get("rep", "scorecards/"+manager+"?"+jan, http.StatusNotFound)
	get("manager", "scorecards/"+peer+"?"+jan, http.StatusNotFound)
	get("manager", "scorecards?"+jan+"&root="+peer, http.StatusNotFound)
	require.Equal(t, []string{"Ravi"}, ids(get("rep", "reports/rep-activities?"+jan, http.StatusOK)["rows"], "member"))
	require.Empty(t, get("rep", "reports/lead-source-rois?"+jan+"&member="+manager, http.StatusForbidden)["rows"])

	// a person reads their own figures with no permission at all, and still nobody else's
	require.Equal(t, []string{rep.String()}, memberIDs(do("bare", http.MethodGet, "?period=2027-01", "", http.StatusOK)))
	require.Equal(t, []string{rep.String()}, ids(get("bare", "scorecards?"+jan, http.StatusOK)["nodes"], "membership_id"))
	get("bare", "scorecards/"+rep.String()+"?"+jan, http.StatusOK)
	get("bare", "scorecards/"+manager+"?"+jan, http.StatusNotFound)
	require.Equal(t, []string{"Ravi"}, ids(get("bare", "reports/rep-activities?"+jan, http.StatusOK)["rows"], "member"))
	get("bare", "reports/follow-up-compliances?"+jan, http.StatusOK)
	require.EqualValues(t, 1, get("bare", "leaderboards?metric=calls&"+jan, http.StatusOK)["me"].(map[string]any)["rank"])

	// the company board names people only to leaderboard.view; others see their own place
	ranked := get("peer", "leaderboards?metric=calls&"+jan, http.StatusOK)
	require.Len(t, ranked["entries"], 3)
	require.Equal(t, true, ranked["can_view_entries"])
	require.EqualValues(t, 3, ranked["total"])
	require.Equal(t, false, ranked["has_more"])
	paged := get("peer", "leaderboards?metric=calls&page_size=2&"+jan, http.StatusOK)
	require.Len(t, paged["entries"], 2)
	require.Equal(t, true, paged["has_more"])
	next := paged["next_cursor"].(string)
	require.Len(t, get("peer", "leaderboards?metric=calls&page_size=2&cursor="+next+"&"+jan, http.StatusOK)["entries"], 1)
	get("peer", "leaderboards?metric=sales&cursor="+next+"&"+jan, http.StatusBadRequest)
	get("peer", "leaderboards?metric=calls&page_size=0&"+jan, http.StatusBadRequest)
	require.EqualValues(t, 2, ranked["me"].(map[string]any)["rank"])
	own := get("rep", "leaderboards?metric=calls&"+jan, http.StatusOK)
	require.Empty(t, own["entries"])
	require.Equal(t, false, own["can_view_entries"])
	require.EqualValues(t, 3, own["total"])
	require.EqualValues(t, 1, own["me"].(map[string]any)["rank"])
	get("rep", "leaderboards?metric=calls&board=team&"+jan, http.StatusBadRequest)

	// growth is the company's, for those holding growth.view; a change against nothing is null
	get("manager", "growth?from_month=2027-01&to_month=2027-01", http.StatusForbidden)
	growth := get("owner", "growth?from_month=2027-01&to_month=2027-03&compare=previous_year", http.StatusOK)
	month := growth["rows"].([]any)[0].(map[string]any)["metrics"].(map[string]any)
	require.EqualValues(t, 100_00, month["sales_paise"])
	require.EqualValues(t, 3, month["team_size"])
	require.Nil(t, growth["mom_bps"].(map[string]any)["sales_paise"])
	require.Len(t, growth["rows"], 1)
	require.Len(t, growth["compare_months"], 1)
	require.Equal(t, "billed", growth["basis"])
	require.Equal(t, "2027-01-20", growth["rows"].([]any)[0].(map[string]any)["through"])
	require.Equal(t, "2026-12-20", growth["mom_compared"].(map[string]any)["against"].(map[string]any)["to"])
	require.Equal(t, map[string]any{"from": "2027-01-01", "to": "2027-01-20"}, growth["period"])
	require.Equal(t, map[string]any{"from": "2026-01-01", "to": "2026-01-20"}, growth["compare_period"])
	require.Equal(t, []any{"2026-27"}, growth["financial_years"])
	get("owner", "growth?fy=2025-26&compare_fy=2026-27", http.StatusBadRequest)
	get("owner", "growth?fy=2026-27&compare_fy=2026-27", http.StatusOK)
}

func memberIDs(v ports.ActivityTargetsResponse) []string {
	out := make([]string, len(v.Members))
	for i, m := range v.Members {
		out[i] = m.MembershipID
	}
	return out
}
