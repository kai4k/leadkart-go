//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(), and
// every wait below is bounded by waitFor.
//
// arch-test:no-synctest — the proof runs the real outbox forwarder and router
// against a real Postgres; virtual time cannot model that.

// The G1 proof (ADR 0070): a company settings change reaches EVERY replica
// (Orders, Inventory and, since GOR-I4, Purchase) through the real outbox, forwarder and router; a stale
// save is a 409 that changes nothing anywhere; a replayed or re-announced event
// is harmless; a replica that missed events converges on the next announcement;
// a tenant gets its first policy through the normal path.

package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/ThreeDotsLabs/watermill/pubsub/gochannel"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	companysettingscommand "github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	csports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	companysettingssubscribers "github.com/leadkart/leadkart-go/internal/companysettings/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventorysubscribers "github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchasesubscribers "github.com/leadkart/leadkart-go/internal/purchase/ports/subscribers"
)

// startPolicyStack starts the forwarder and a router with the seed and Inventory
// subscribers, and the Orders one too unless ordersLate.
func startPolicyStack(t *testing.T, pool *pgxpool.Pool, ordersLate bool) hosttest.PolicyStack {
	t.Helper()
	log := hosttest.SilentLogger()
	tx := pg.NewTransactor(pool)
	s := hosttest.PolicyStack{
		Orders:    ordersadapters.NewPolicyReplicaRepository(pool, tx),
		Inventory: inventoryadapters.NewPolicyReplicaRepository(pool, tx),
		Purchase:  purchaseadapters.NewPolicyReplicaRepository(pool, tx),
		Pool:      pool,
		Pubsub:    gochannel.NewGoChannel(gochannel.Config{}, watermill.NewSlogLogger(log)),
		Tx:        tx,
	}
	t.Cleanup(func() { _ = s.Pubsub.Close() })

	settings := companysettingsadapters.NewSettingsRepository(pool, tx)
	var handlers []cqrs.EventHandler
	handlers = append(handlers, companysettingssubscribers.Handlers(
		companysettingssubscribers.NewTenantRegisteredSubscriber(companysettingscommand.NewSeedSettingsHandler(settings, time.Now)))...)
	handlers = append(handlers, inventorysubscribers.Handlers(nil, nil,
		inventorysubscribers.NewPolicyChangedSubscriber(inventorycommand.NewApplyPolicyHandler(tx, s.Inventory), log), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)...)
	handlers = append(handlers, purchasesubscribers.Handlers(
		purchasesubscribers.NewPolicyChangedSubscriber(purchasecommand.NewApplyPolicyHandler(tx, s.Purchase), log))...)
	if !ordersLate {
		handlers = append(handlers, s.OrdersHandlers()...)
	}
	s.RunRouter(t, handlers)

	forwarder, err := messaging.NewOutboxForwarder(pool, s.Pubsub, watermill.NewSlogLogger(log))
	if err != nil {
		t.Fatalf("messaging.NewOutboxForwarder: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() {
		if err := forwarder.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Logf("forwarder: %v", err)
		}
	}()
	t.Cleanup(func() { _ = forwarder.Close() })
	return s
}

func TestHTTP_CompanySettings_AChangeReachesBothReplicasAndReplayIsHarmless(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	// Orders starts LATE: it misses the first versions, as if their events had dead-lettered.
	stack := startPolicyStack(t, f.Pool, true)
	reg := f.RegisterAndLogin(t, "cs-replicas")
	tok := reg.AccessToken
	tid := tenancy.ID(reg.TenantID)
	inventoryAt := func(v int64) bool {
		got, err := stack.Inventory.ReadPolicy(t.Context(), tid)
		return err == nil && got.Version == v
	}

	// 1. A new tenant gets its policy through the normal path: version 1 (history
	//    row, policy_changed event), and the replica that is listening learns it.
	hosttest.WaitFor(t, "the seeded version 1 in Inventory's replica", func() bool { return inventoryAt(1) })
	seeded := hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsSettings, tok, nil), http.StatusOK)
	if seeded.Version != 1 {
		t.Fatalf("companysettings version = %d, want 1 (seeded at registration)", seeded.Version)
	}
	// The seeded version starts the company with the statutory GST rates (owner, 2026-12-11), and the
	// listening replica learns them with it.
	if v, err := stack.Inventory.ReadPolicy(t.Context(), tid); err != nil || !slices.Equal(rateBps(v.Policy.Tax.GSTRates), []int{0, 500, 1800, 4000}) {
		t.Fatalf("seeded rates in Inventory's replica = %+v (%v), want the GST 2.0 slabs", v.Policy.Tax.GSTRates, err)
	}
	hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, tok,
		hosttest.CsPatch(1, "", map[string]map[string]any{"expiry": {"stop_months_before": 2}})), http.StatusOK)
	hosttest.WaitFor(t, "version 2 in Inventory's replica", func() bool { return inventoryAt(2) })
	if v, _ := stack.Orders.ReadPolicy(t.Context(), tid); v.Version != 0 || !hosttest.EqualPolicies(t, v.Policy, commercepolicy.Default()) {
		t.Fatalf("Orders was not listening yet: its replica must read the defaults at version 0, got v%d", v.Version)
	}

	// 2. Anti-entropy: Orders starts listening and the daily job re-announces the
	//    current version; the replica that missed everything converges.
	stack.RunRouter(t, stack.OrdersHandlers())
	companySettings := host.WireCompanySettings(hosttest.DepsOf(f.Pool, nil))
	republish := func() {
		t.Helper()
		if err := companySettings.Commands.Republish.Handle(t.Context(), companysettingscommand.RepublishCommand{TenantID: tid}); err != nil {
			t.Fatalf("republish: %v", err)
		}
	}
	republish()
	hosttest.WaitFor(t, "both replicas at version 2 after the republish", func() bool { _, ok := stack.ReplicasAt(t, reg.TenantID, 2); return ok })

	// 3. A change reaches EVERY replica, with the whole policy; Purchase answers its
	//    tolerances from its own replica (GOR-I4).
	patched := hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, tok,
		hosttest.CsPatch(2, "purchase tolerances per the accounts head", map[string]map[string]any{"expiry": {"stop_months_before": 3}, "credit": {"enabled": true}, "purchase": {"rate_tolerance_bps": 300}})), http.StatusOK)
	if patched.Version != 3 {
		t.Fatalf("patched version = %d", patched.Version)
	}
	hosttest.WaitFor(t, "version 3 in every replica", func() bool { _, ok := stack.ReplicasAt(t, reg.TenantID, 3); return ok })
	got, _ := stack.ReplicasAt(t, reg.TenantID, 3)
	if got.Policy.Expiry.StopMonthsBefore != 3 || !got.Policy.Credit.Enabled {
		t.Fatalf("replica policy = %+v", got.Policy.Expiry)
	}
	if tol, err := stack.Purchase.PurchaseTolerances(t.Context(), tid); err != nil || tol.RateToleranceBps != 300 {
		t.Fatalf("purchase tolerances = %+v (%v), want rate tolerance 300 from Purchase's own replica", tol, err)
	}

	// 4. A stale save is a 409 and nothing moves: not the policy, not either replica.
	stale := f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, tok,
		hosttest.CsPatch(2, "", map[string]map[string]any{"expiry": {"stop_months_before": 9}}))
	if stale.Status != http.StatusConflict || hosttest.ErrorCode(t, stale.Body) != "settings_version_conflict" {
		t.Fatalf("stale save: %d %s", stale.Status, stale.Body)
	}
	time.Sleep(300 * time.Millisecond) // arch-test:wait-justified — negative proof: a wrongly emitted event would need the real forwarder and router to arrive; there is nothing to poll for
	if v, ok := stack.ReplicasAt(t, reg.TenantID, 3); !ok || v.Policy.Expiry.StopMonthsBefore != 3 {
		t.Fatalf("a stale save reached a replica: %+v", v)
	}

	// 5. The GST list is part of the policy: adding a rate reaches both replicas too.
	rate := hosttest.CsDecode[csports.GSTRateChangedDto](t, f.AuthedJSON(t, http.MethodPost, hosttest.CsRates, tok,
		map[string]any{"rate_bps": 500, "label": "GST 5% (CA)", "confirmed_by": "A. Mehta (CA)", "confirmed_on": "2026-10-30", "reason": "per CA"}), http.StatusCreated)
	hosttest.WaitFor(t, "version 4 with the rate in both replicas", func() bool { _, ok := stack.ReplicasAt(t, reg.TenantID, 4); return ok })
	got, _ = stack.ReplicasAt(t, reg.TenantID, 4)
	if len(got.Policy.Tax.GSTRates) != 5 || !slices.ContainsFunc(got.Policy.Tax.GSTRates, func(r commercepolicy.GSTRate) bool { return r.ID == rate.ID }) {
		t.Fatalf("replica rates = %+v", got.Policy.Tax.GSTRates)
	}

	// 6. Replay is harmless: the job re-announces the current version twice more
	//    (the same alias, flagged); the replicas stay at 4, unchanged, and the
	//    companysettings history gains no row.
	before := hosttest.CsDecode[csports.ListHistoryResponse](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsHistory, tok, nil), http.StatusOK)
	republish()
	republish()
	time.Sleep(500 * time.Millisecond) // arch-test:wait-justified — negative proof: a re-announced event must have been delivered and ignored; there is nothing to poll for
	if _, ok := stack.ReplicasAt(t, reg.TenantID, 4); !ok {
		t.Fatal("a re-announced version disturbed a replica")
	}
	after := hosttest.CsDecode[csports.ListHistoryResponse](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsHistory, tok, nil), http.StatusOK)
	if len(after.Items) != len(before.Items) || after.Items[0].Version != 4 {
		t.Fatalf("a republish wrote history: %d -> %d rows", len(before.Items), len(after.Items))
	}

	// 7. A re-announcement is not a change: it has its own alias and the tenant
	//    audit timeline does not list it (review M2). Real changes are listed.
	timeline := f.AuthedJSON(t, http.MethodGet, "/api/v1/tenants/"+reg.TenantID+"/audit/events?page_size=200", tok, nil)
	if timeline.Status != http.StatusOK {
		t.Fatalf("tenant audit timeline: %d %s", timeline.Status, timeline.Body)
	}
	var events struct {
		Events []struct {
			Action string `json:"action"`
		} `json:"events"`
	}
	if err := json.Unmarshal(timeline.Body, &events); err != nil {
		t.Fatal(err)
	}
	changed := 0
	for _, e := range events.Events {
		if strings.Contains(e.Action, "republished") {
			t.Fatalf("the timeline lists a republish: %s", e.Action)
		}
		if e.Action == "companysettings.policy_changed.v1" {
			changed++
		}
	}
	if changed == 0 {
		t.Fatalf("real changes must still be listed: %s", timeline.Body)
	}
}

// rateBps is each rate's rate, in the list's order.
func rateBps(rs []commercepolicy.GSTRate) []int {
	out := make([]int, len(rs))
	for i, r := range rs {
		out[i] = r.RateBps
	}
	return out
}
