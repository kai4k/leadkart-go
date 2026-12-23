//go:build integration

// arch-test:no-timeout-needed — newHTTPChainFixtureOf → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

package host_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/tasks/taskstest"
)

// One to-do per intent (D3): a call logged with a callback window is the CRM reminder's trigger, never a work item.
// The cmd/api fixtures run no worker router, so the reminder itself is proved by the CRM subscriber's unit test
// (call_logged_test.go) and Tasks' registration by the worker's wiring test; here the wire carries the window, a bad
// window is 422, and no work item exists for the lead after a call with a window or a conversion.
func TestHTTP_CallbackMakesOneToDo(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ host.IdentityWiring) (crmapp.Application, ordersapp.Application, []host.ServerOption) {
		return host.WireCrm(hosttest.DepsOf(pool, time.Now)), host.WireOrders(hosttest.DepsOf(pool, nil)), nil
	})
	owner := f.RegisterAndLogin(t, "onetodo")
	lead := f.SeedCrmLead(t, owner.TenantID, owner.MembershipID, "new")
	calls := "/api/v1/crm/leads/" + lead + "/calls"
	start := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	end := start.Add(2 * time.Hour)

	if r := f.AuthedJSON(t, http.MethodPost, calls, owner.AccessToken, crmports.LogCallRequest{Outcome: "callback_requested", CallbackWindowStartAt: &start}); r.Status != http.StatusUnprocessableEntity || hosttest.ErrCodeOf(r) != "invalid_callback_window" {
		t.Fatalf("a start without an end = %d %s, want 422 invalid_callback_window", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, calls, owner.AccessToken, crmports.LogCallRequest{Outcome: "callback_requested", CallbackWindowStartAt: &end, CallbackWindowEndAt: &start}); r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("an end before the start = %d %s, want 422", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, calls, owner.AccessToken, crmports.LogCallRequest{Outcome: "callback_requested", CallbackWindowStartAt: &start, CallbackWindowEndAt: &end}); r.Status != http.StatusCreated {
		t.Fatalf("a call with a window = %d %s, want 201", r.Status, r.Body)
	}

	logs := crmtest.LeadCallLogs(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), lead)
	workItems := taskstest.LeadWorkItemCount(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), lead)
	if len(logs) != 1 || !pgconv.TimeFromPg(logs[0].CallbackWindowStartAt).Equal(start) || !pgconv.TimeFromPg(logs[0].CallbackWindowEndAt).Equal(end) || workItems != 0 {
		t.Fatalf("stored call logs %d (want 1) window %+v (want %v–%v), work items %d (want 0)", len(logs), logs, start, end, workItems)
	}
}

// A conversion raises no work item: the follow-up after a sale is a CRM reminder or nothing (D3).
func TestHTTP_ConversionMakesNoWorkItem(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ host.IdentityWiring) (crmapp.Application, ordersapp.Application, []host.ServerOption) {
		return host.WireCrm(hosttest.DepsOf(pool, time.Now)), host.WireOrders(hosttest.DepsOf(pool, nil)), nil
	})
	owner := f.RegisterAndLogin(t, "noworkitem")
	lead := f.SeedCrmLead(t, owner.TenantID, owner.MembershipID, "new")
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads/"+lead+"/convert", owner.AccessToken, nil); r.Status >= 300 {
		t.Fatalf("convert = %d %s", r.Status, r.Body)
	}
	if workItems := taskstest.LeadWorkItemCount(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), lead); workItems != 0 {
		t.Fatalf("work items after a conversion = %d, want 0", workItems)
	}
}
