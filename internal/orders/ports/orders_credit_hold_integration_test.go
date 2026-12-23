//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally;
// per-request HTTP uses t.Context(), and every wait below is bounded by waitFor.
//
// arch-test:no-synctest — the proof runs the real outbox forwarder and routers against a real Postgres; virtual time
// cannot model that.

// Apply credit plan 2 Task 12 review I1: the 409 credit_hold body, proven on the wire from the confirm route.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	companysettingscommand "github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	csports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	companysettingssubscribers "github.com/leadkart/leadkart-go/internal/companysettings/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// creditHoldWire is the 409 credit_hold body as the wire carries it: a key the answer leaves out is nil, so the test
// proves each is served, not only that it is zero.
type creditHoldWire struct {
	Error              string   `json:"error"`
	Reasons            []string `json:"reasons"`
	ExposurePaise      *int64   `json:"exposure_paise"`
	LimitPaise         *int64   `json:"limit_paise"`
	CreditToApplyPaise *int64   `json:"credit_to_apply_paise"`
}

// A customer with an advance of 5,000 on account, an order whose token is held and a limit it cannot fit: the confirm
// answers 409 credit_hold with the reason, the exposure net of the credit to apply (-5,000: nothing is owed or unbilled),
// the limit and the credit to apply.
func TestHTTP_Orders_CreditHoldAnswersTheCreditToApplyOnTheWire(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	tx := pg.NewTransactor(f.Pool)
	settings := companysettingsadapters.NewSettingsRepository(f.Pool, tx)
	replicas := ordersadapters.NewPolicyReplicaRepository(f.Pool, tx)
	extra := companysettingssubscribers.Handlers(
		companysettingssubscribers.NewTenantRegisteredSubscriber(companysettingscommand.NewSeedSettingsHandler(settings, time.Now)))
	extra = append(extra, hosttest.PolicyStack{Orders: replicas, Tx: tx}.OrdersHandlers()...)
	hosttest.StartFulfilmentStackWith(t, f.Pool, hosttest.FulfilmentOptions{Extra: extra})

	o := hosttest.NewTokenOrder(t, f, "credit-hold")
	tid := tenancy.ID(o.Owner.TenantID)
	hosttest.WaitFor(t, "the seeded settings (version 1)", func() bool {
		r := f.AuthedJSON(t, http.MethodGet, hosttest.CsSettings, o.Owner.AccessToken, nil)
		var dto csports.SettingsDto
		return r.Status == http.StatusOK && json.Unmarshal(r.Body, &dto) == nil && dto.Version == 1
	})
	// Credit control is on in the seeded settings.
	hosttest.WaitFor(t, "version 1 in Orders' replica, credit control on", func() bool {
		v, err := replicas.ReadPolicy(t.Context(), tid)
		return err == nil && v.Version == 1 && v.Policy.Credit.Enabled
	})

	const advance, limit = 5_000, 1
	o.RecordReceipt(t, advance, "")
	o.RecordToken(t, 30_000)
	hosttest.WaitFor(t, "the order takes the receipt as its token", func() bool { return o.Read(t).State == "token_paid" })
	hosttest.WaitFor(t, "the token is held", func() bool { d := o.Read(t); return d.Token != nil && d.Token.Earmark == "held" })

	lim := int64(limit)
	set := ordersports.SetCustomerAccountRequest{LimitPaise: &lim, Hold: "auto", Reason: "a small limit", ExpectedVersion: 0}
	if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/orders/customer-accounts/"+o.Lead, o.Owner.AccessToken, set); r.Status != http.StatusOK {
		t.Fatalf("set the account: %d %s", r.Status, r.Body)
	}

	r := f.AuthedJSON(t, http.MethodPost, o.Path+"/confirm", o.Owner.AccessToken, nil)
	var got creditHoldWire
	if r.Status != http.StatusConflict || json.Unmarshal(r.Body, &got) != nil {
		t.Fatalf("confirm: %d %s, want 409 credit_hold", r.Status, r.Body)
	}
	if got.Error != "credit_hold" || !slices.Equal(got.Reasons, []string{"over_limit"}) ||
		got.CreditToApplyPaise == nil || *got.CreditToApplyPaise != advance ||
		got.ExposurePaise == nil || *got.ExposurePaise != -advance || got.LimitPaise == nil || *got.LimitPaise != limit {
		t.Errorf("409 body: %s, want credit_hold, reasons [over_limit], credit_to_apply_paise %d, exposure_paise %d, limit_paise %d",
			r.Body, advance, -advance, limit)
	}
}
