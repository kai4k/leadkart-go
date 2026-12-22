//go:build integration

// arch-test:no-timeout-needed — newE2EFixtureAt → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally;
// per-request HTTP uses t.Context().

// W1 sales rules: a confirm reads the company's advance mode. A company that asks a percent advance and has been paid
// none is refused with what is due and what is paid.

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// storeOrdersPolicy writes orders' policy replica of the company as the settings event would, the default changed by edit.
func storeOrdersPolicy(t *testing.T, f e2eFixture, tenantID string, edit func(*commercepolicy.Policy)) {
	t.Helper()
	pol := commercepolicy.Default()
	edit(&pol)
	repo := ordersadapters.NewPolicyReplicaRepository(f.Pool, pg.NewTransactor(f.Pool))
	stored, err := repo.StoreIfNewer(tenancy.WithID(t.Context(), tenancy.ID(tenantID)), tenant.ID(tenantID), commercepolicy.Versioned{Version: 1, Policy: pol})
	if err != nil || !stored {
		t.Fatalf("store the policy: stored=%v %v", stored, err)
	}
}

func TestE2E_OrdersConfirmAdvanceNotMet(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	o := newTokenOrder(t, f, "advance-not-met")
	storeOrdersPolicy(t, f, o.owner.TenantID, func(p *commercepolicy.Policy) {
		p.Payment.AdvanceMode, p.Payment.AdvanceValue = commercepolicy.AdvancePercent, 2_500
	})
	due := commercepolicy.AdvanceRequiredPaise(commercepolicy.Payment{AdvanceMode: commercepolicy.AdvancePercent, AdvanceValue: 2_500}, o.read(t).GrandTotalPaise)
	if due <= 0 {
		t.Fatalf("advance due %d, want a share of the grand total", due)
	}

	hdr := map[string]string{"X-Command-Id": uuid.NewString()}
	for _, attempt := range []string{"first", "replay"} {
		r := f.doWithHeaders(t, http.MethodPost, o.path+"/confirm", o.owner.AccessToken, nil, hdr)
		var got ordersports.AdvanceNotMetProblem
		if r.status != http.StatusConflict || json.Unmarshal(r.body, &got) != nil {
			t.Fatalf("%s confirm: %d %s", attempt, r.status, r.body)
		}
		if got.Error != "advance_not_met" || got.RequiredPaise != due || got.PaidPaise != 0 {
			t.Fatalf("%s confirm: %s, want advance_not_met required %d paid 0", attempt, r.body, due)
		}
	}
	if state := o.read(t).State; state != "quotation_approved" {
		t.Fatalf("the refused confirm moved the order to %s", state)
	}
}
