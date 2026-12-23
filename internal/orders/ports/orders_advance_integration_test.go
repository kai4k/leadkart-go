//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally;
// per-request HTTP uses t.Context().

// W1 sales rules: a confirm reads the company's advance mode. A company that asks a percent advance and has been paid
// none is refused with what is due and what is paid.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestHTTP_OrdersConfirmAdvanceNotMet(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	o := hosttest.NewTokenOrder(t, f, "advance-not-met")
	hosttest.StoreOrdersPolicy(t, f, o.Owner.TenantID, func(p *commercepolicy.Policy) {
		p.Payment.AdvanceMode, p.Payment.AdvanceValue = commercepolicy.AdvancePercent, 2_500
	})
	due := commercepolicy.AdvanceRequiredPaise(commercepolicy.Payment{AdvanceMode: commercepolicy.AdvancePercent, AdvanceValue: 2_500}, o.Read(t).GrandTotalPaise)
	if due <= 0 {
		t.Fatalf("advance due %d, want a share of the grand total", due)
	}

	hdr := map[string]string{"X-Command-Id": uuid.NewString()}
	for _, attempt := range []string{"first", "replay"} {
		r := f.DoWithHeaders(t, http.MethodPost, o.Path+"/confirm", o.Owner.AccessToken, nil, hdr)
		var got ordersports.AdvanceNotMetProblem
		if r.Status != http.StatusConflict || json.Unmarshal(r.Body, &got) != nil {
			t.Fatalf("%s confirm: %d %s", attempt, r.Status, r.Body)
		}
		if got.Error != "advance_not_met" || got.RequiredPaise != due || got.PaidPaise != 0 {
			t.Fatalf("%s confirm: %s, want advance_not_met required %d paid 0", attempt, r.Body, due)
		}
	}
	if state := o.Read(t).State; state != "quotation_approved" {
		t.Fatalf("the refused confirm moved the order to %s", state)
	}
}
