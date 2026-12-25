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

	"github.com/leadkart/leadkart-go/internal/analytics/domain/activitytarget"
	"github.com/leadkart/leadkart-go/internal/analytics/ports"
	"github.com/leadkart/leadkart-go/internal/analytics/service"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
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
	}
	application := service.NewApplication(pool, tx, service.Neighbours{
		Team: reports{manager: {rep.String()}},
		Members: members{
			{MembershipID: manager, Name: "Meera", Active: true, Rank: 2},
			{MembershipID: rep.String(), Name: "Ravi", Active: true, ReportsTo: manager, Rank: 1},
			{MembershipID: peer, Name: "Zoya", Active: true, Rank: 1},
		},
		Offset: func(context.Context, tenancy.ID) (int, error) { return 330, nil },
		Now:    func() time.Time { return time.Date(2027, 1, 20, 5, 0, 0, 0, time.UTC) },
	})

	day := func(d int) time.Time { return time.Date(2027, 1, d, 6, 0, 0, 0, time.UTC) }
	lead, order, undone := uuid.New(), uuid.NewString(), uuid.NewString()
	confirmed := func(orderID, request string) *ordersevents.OrderConfirmedV1 {
		return &ordersevents.OrderConfirmedV1{
			TenantIDClaim: company, OrderID: orderID, ReservationRequestID: request, CustomerLeadID: lead.String(),
			SellerMembershipID: rep.String(), GrandTotalPaise: 118_00, ConfirmedAtUTC: day(6),
		}
	}
	events := []any{
		&crmevents.CrmCallLoggedV1{
			TenantIDClaim: company, CallID: uuid.New(), LeadID: lead, Outcome: "connected", LoggedByMembershipID: rep, OccurredAtUTC: day(4),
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
	ports.AddRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), application, verifier, freshStamps{})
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
}

func memberIDs(v ports.ActivityTargetsResponse) []string {
	out := make([]string, len(v.Members))
	for i, m := range v.Members {
		out[i] = m.MembershipID
	}
	return out
}
