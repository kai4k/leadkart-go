//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(); the
// polls are bounded by waitFor (15s).
//
// arch-test:no-synctest — the alert travels scan -> outbox -> forwarder -> router
// -> notifications subscriber across SQL and HTTP, which synctest cannot model.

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
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventoryjobs "github.com/leadkart/leadkart-go/internal/inventory/app/jobs"
	notificationsadapters "github.com/leadkart/leadkart-go/internal/notifications/adapters"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	notificationssubscribers "github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

// holdersRecipients is the bridge cmd/worker binds: Identity's permission holders.
type holdersRecipients struct {
	holders *identityadapters.PermissionHolderReader
}

func (r holdersRecipients) StockAlertRecipients(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error) {
	p := permission.IdentityPermissions
	return r.holders.ActiveMembershipsHoldingAny(ctx, tenantID, []string{p.Meta.TenantAdmin, p.Inventory.Stock.Manage})
}

// Required proof of G2: an expiry alert (and a reorder alert and an
// expired-on-hand alert) reaches a REAL user's inbox through the whole path: scan,
// outbox, forwarder, router, Notifications, the recipient resolved from Identity.
func TestHTTP_StockAlerts_AnExpiryAlertReachesTheCompanyAdministrator(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tx := pg.NewTransactor(f.Pool)
	log := hosttest.SilentLogger()

	repo := notificationsadapters.NewNotificationRepository(f.Pool, tx)
	create := notificationscommand.NewCreateNotificationHandler(repo, time.Now, func() notification.ID { return notification.ID(uuid.NewString()) })
	sub := notificationssubscribers.NewStockAlertSubscriber(create, holdersRecipients{holders: identityadapters.NewPermissionHolderReader(f.Pool, tx)}, log)
	stack := hosttest.PolicyStack{Pool: f.Pool, Tx: tx, Pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log))}
	t.Cleanup(func() { _ = stack.Pubsub.Close() })
	stack.RunRouter(t, []cqrs.EventHandler(notificationssubscribers.StockAlertHandlers(sub)))
	forwarder, err := messaging.NewOutboxForwarder(f.Pool, stack.Pubsub, watermill.NewSlogLogger(log))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() {
		if err := forwarder.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Logf("forwarder: %v", err)
		}
	}()
	t.Cleanup(func() { _ = forwarder.Close() })

	reg := f.RegisterAndLogin(t, "stockalert")
	tok := reg.AccessToken
	tid := uuid.MustParse(reg.TenantID)
	now := time.Now().UTC()
	month := func(plus int) time.Time { return expiry.MonthEnd(now.Year(), now.Month()+time.Month(plus)) }

	// Stock expiring: printed two months ahead, so the last sellable day (the default stop is
	// the start of the printed month) is the end of next month: 31 to 62 days away, the 90-day tier.
	p := hosttest.InvCreateProduct(t, f, tok, "ALERT-1", map[string]any{"reorder_level": 100})
	if r := hosttest.InvAddBatch(t, f, tok, p, "SOON", month(2), map[string]any{"initial_quantity": 10}); r.Status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", r.Status, r.Body)
	}
	// Expired stock not set apart: an empty batch in a past printed month, stocked by an adjustment.
	old := hosttest.InvAddBatch(t, f, tok, p, "OLD", month(-1), nil)
	oldID, _ := hosttest.InvObj(t, old.Body)["batch_id"].(string)
	if r := hosttest.InvMove(t, f, tok, oldID, "adjustment", 5); r.Status != http.StatusCreated {
		t.Fatalf("adjustment: %d %s", r.Status, r.Body)
	}

	replica := inventoryadapters.NewPolicyReplicaRepository(f.Pool, tx)
	scanner := inventoryjobs.NewScanner(inventoryadapters.NewAlertScanRepository(f.Pool, tx),
		replica, log, time.Now)
	n, err := scanner.ScanExpiry(t.Context(), tid)
	if err != nil || n != 2 {
		t.Fatalf("first expiry scan raised %d alerts, err %v; want 2 (the tier and the expired batch)", n, err)
	}
	if r, err := scanner.ScanReorder(t.Context(), tid); err != nil || r != 1 {
		t.Fatalf("reorder scan raised %d, err %v; want 1", r, err)
	}

	has := func(category, titlePart string) bool {
		for _, it := range hosttest.Inbox(t, f, tok) {
			if it.Category == category && strings.Contains(it.Title, titlePart) {
				return true
			}
		}
		return false
	}
	hosttest.WaitFor(t, "the expiry alert in the administrator inbox", func() bool { return has("stock_expiring", "ALERT-1 batch SOON") })
	hosttest.WaitFor(t, "the expired-on-hand alert", func() bool { return has("stock_expiring", "Expired stock to set apart: ALERT-1 batch OLD, 5 units") })
	hosttest.WaitFor(t, "the reorder alert", func() bool { return has("stock_below_reorder", "Below reorder level: ALERT-1") })
	for _, it := range hosttest.Inbox(t, f, tok) {
		if strings.Contains(it.Title, "SOON") && (!strings.Contains(it.DeepLink, "/inventory/batches/") || !strings.Contains(it.Body, "last day to sell")) {
			t.Fatalf("the alert must say when to stop selling and link to the batch: %+v", it)
		}
	}

	// INB-C2: each alert names its record for the web's route: the batch, the product; never the
	// source key's dedup suffix. INB-C1: a dismissed alert leaves the inbox unless asked for.
	type wire struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Target *struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"target"`
	}
	list := func(query string) []wire {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/notifications?page_size=100"+query, tok, nil)
		var page struct {
			Items []wire `json:"items"`
		}
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &page) != nil {
			t.Fatalf("inbox%s: %d %s", query, r.Status, r.Body)
		}
		return page.Items
	}
	var reorder wire
	for _, it := range list("") {
		switch {
		case strings.Contains(it.Title, "OLD"):
			if it.Target == nil || it.Target.Kind != "batch" || it.Target.ID != oldID {
				t.Errorf("expired-batch target %+v, want batch %s", it.Target, oldID)
			}
		case strings.Contains(it.Title, "Below reorder"):
			reorder = it
			if it.Target == nil || it.Target.Kind != "product" || it.Target.ID != p {
				t.Errorf("reorder target %+v, want product %s", it.Target, p)
			}
		}
	}
	if d := f.AuthedJSON(t, http.MethodPost, "/api/v1/notifications/"+reorder.ID+"/dismiss", tok, nil); d.Status >= 300 {
		t.Fatalf("dismiss: %d %s", d.Status, d.Body)
	}
	for _, it := range list("") {
		if it.ID == reorder.ID {
			t.Errorf("a dismissed notification is in the default inbox")
		}
	}
	if got := list("&include=dismissed"); len(got) != 3 {
		t.Errorf("include=dismissed: %d notifications, want all 3", len(got))
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/notifications?include=everything", tok, nil); r.Status != http.StatusBadRequest {
		t.Errorf("include=everything: %d, want 400", r.Status)
	}

	// No daily repeat: scanning again inside the same tier and day raises nothing.
	if n, err := scanner.ScanExpiry(t.Context(), tid); err != nil || n != 0 {
		t.Fatalf("a second scan raised %d alerts, err %v; want 0", n, err)
	}
	if n, err := scanner.ScanReorder(t.Context(), tid); err != nil || n != 0 {
		t.Fatalf("a second reorder scan raised %d, err %v; want 0", n, err)
	}
}

// Review G2 mutant: alerts go to ACTIVE members only. A deactivated member who holds the
// role stops being an addressee; the owner still is.
func TestHTTP_StockAlerts_RecipientsAreActiveMembersOnly(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tx := pg.NewTransactor(f.Pool)
	holders := holdersRecipients{holders: identityadapters.NewPermissionHolderReader(f.Pool, tx)}
	owner := f.RegisterAndLogin(t, "recipients")
	second := f.AddSecondOwner(t, owner, "recipients-2")
	tid := tenancy.ID(owner.TenantID)

	got, err := holders.StockAlertRecipients(t.Context(), tid)
	if err != nil {
		t.Fatal(err)
	}
	ids := func(ms []memberid.ID) []string {
		out := make([]string, 0, len(ms))
		for _, m := range ms {
			out = append(out, m.String())
		}
		return out
	}
	if !slices.Contains(ids(got), owner.MembershipID) || !slices.Contains(ids(got), second.MembershipID) {
		t.Fatalf("both owners are addressees while active: %v", ids(got))
	}

	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+second.MembershipID+"/departures", owner.AccessToken,
		map[string]any{"reason": "left the company"})
	if r.Status != http.StatusNoContent && r.Status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.Status, r.Body)
	}
	got, err = holders.StockAlertRecipients(t.Context(), tid)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(ids(got), second.MembershipID) || !slices.Contains(ids(got), owner.MembershipID) {
		t.Fatalf("only the active owner is an addressee after deactivation: %v", ids(got))
	}
}
