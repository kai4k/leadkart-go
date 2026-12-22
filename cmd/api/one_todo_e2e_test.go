//go:build integration

// arch-test:no-timeout-needed — newE2EChainFixtureOf → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

package main

import (
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/tasks/taskstest"
)

// One to-do per intent (D3): a call logged with a callback window is the CRM reminder's trigger, never a work item.
// The cmd/api fixtures run no worker router, so the reminder itself is proved by the CRM subscriber's unit test
// (call_logged_test.go) and Tasks' registration by the worker's wiring test; here the wire carries the window, a bad
// window is 422, and no work item exists for the lead after a call with a window or a conversion.
func TestE2E_CallbackMakesOneToDo(t *testing.T) {
	t.Parallel()
	f, _ := newE2EChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		return wireCrm(depsOf(pool, time.Now)), wireOrders(depsOf(pool, nil)), nil
	})
	owner := f.registerAndLogin(t, "onetodo")
	lead := f.seedCrmLead(t, owner.TenantID, owner.MembershipID, "new")
	calls := "/api/v1/crm/leads/" + lead + "/calls"
	start := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	end := start.Add(2 * time.Hour)

	if r := f.authedJSON(t, http.MethodPost, calls, owner.AccessToken, crmports.LogCallRequest{Outcome: "callback_requested", CallbackWindowStartAt: &start}); r.status != http.StatusUnprocessableEntity || errCodeOf(r) != "invalid_callback_window" {
		t.Fatalf("a start without an end = %d %s, want 422 invalid_callback_window", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, calls, owner.AccessToken, crmports.LogCallRequest{Outcome: "callback_requested", CallbackWindowStartAt: &end, CallbackWindowEndAt: &start}); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("an end before the start = %d %s, want 422", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, calls, owner.AccessToken, crmports.LogCallRequest{Outcome: "callback_requested", CallbackWindowStartAt: &start, CallbackWindowEndAt: &end}); r.status != http.StatusCreated {
		t.Fatalf("a call with a window = %d %s, want 201", r.status, r.body)
	}

	logs := crmtest.LeadCallLogs(t.Context(), t, f.Pool, tenant.ID(owner.TenantID), lead)
	workItems := taskstest.LeadWorkItemCount(t.Context(), t, f.Pool, tenant.ID(owner.TenantID), lead)
	if len(logs) != 1 || !pgconv.TimeFromPg(logs[0].CallbackWindowStartAt).Equal(start) || !pgconv.TimeFromPg(logs[0].CallbackWindowEndAt).Equal(end) || workItems != 0 {
		t.Fatalf("stored call logs %d (want 1) window %+v (want %v–%v), work items %d (want 0)", len(logs), logs, start, end, workItems)
	}
}

// A conversion raises no work item: the follow-up after a sale is a CRM reminder or nothing (D3).
func TestE2E_ConversionMakesNoWorkItem(t *testing.T) {
	t.Parallel()
	f, _ := newE2EChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		return wireCrm(depsOf(pool, time.Now)), wireOrders(depsOf(pool, nil)), nil
	})
	owner := f.registerAndLogin(t, "noworkitem")
	lead := f.seedCrmLead(t, owner.TenantID, owner.MembershipID, "new")
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/crm/leads/"+lead+"/convert", owner.AccessToken, nil); r.status >= 300 {
		t.Fatalf("convert = %d %s", r.status, r.body)
	}
	if workItems := taskstest.LeadWorkItemCount(t.Context(), t, f.Pool, tenant.ID(owner.TenantID), lead); workItems != 0 {
		t.Fatalf("work items after a conversion = %d, want 0", workItems)
	}
}
