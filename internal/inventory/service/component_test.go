//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): none of its own. This is the module's component test:
// the Inventory built by this package, driven through its real HTTP routes and event handlers, with fake
// neighbours. One happy path per main journey; the rules are proven in domain/ and app/.
//
// arch-test:no-timeout-needed — in-process handlers over a local database.

package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	companysettingsevents "github.com/leadkart/leadkart-go/internal/companysettings/integrationevents"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventoryports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	"github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/inventory/service"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// nolint:gochecknoglobals // canonical TestMain shared-fixture pattern
var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	// The host's registry seals the list specs before it serves (ADR 0089).
	for _, s := range inventoryports.ListSpecs() {
		if err := listquery.Seal(s); err != nil {
			panic(err)
		}
	}
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) { sharedPG = c })
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil && code == 0 {
		_, _ = os.Stderr.WriteString("goleak: " + err.Error() + "\n")
		code = 1
	}
	os.Exit(code)
}

// The fakes that stand for the rest of the system.

type fakeTokens map[string]*tokenclaims.Claims

func (f fakeTokens) Verify(token string) (*tokenclaims.Claims, error) {
	if c, ok := f[token]; ok {
		return c, nil
	}
	return nil, errors.New("unknown token")
}

type freshStamps struct{}

func (freshStamps) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

type fakeMembers struct{}

func (fakeMembers) MemberNames(_ context.Context, _ tenancy.ID, memberIDs []string) (map[string]string, error) {
	names := map[string]string{}
	for _, id := range memberIDs {
		names[id] = "Member " + id[len(id)-4:]
	}
	return names, nil
}

type noSuppliers struct{}

func (noSuppliers) Facts(context.Context, tenancy.ID, command.SupplierFactsAsk) (command.SupplierFactSet, error) {
	return command.SupplierFactSet{}, nil
}

type noHeldRows struct{}

func (noHeldRows) HeldRow(context.Context, tenancy.ID, uuid.UUID) (bulkimport.HeldRowView, error) {
	return bulkimport.HeldRowView{}, errors.New("no held rows")
}

type noRescan struct{}

func (noRescan) EnqueueExpiryRescan(context.Context, uuid.UUID) error { return nil }

// component is one company's Inventory, running.
type component struct {
	url      string
	tenantID uuid.UUID
	rateID   string
	// asker and approver are two members of the company holding every inventory permission.
	asker, approver string
	on              func(t *testing.T, handler string, event any)
}

func newComponent(t *testing.T) component {
	t.Helper()
	pool := sharedPG.Pool(t)
	tx := pg.NewTransactor(pool)
	n := service.Neighbours{Members: fakeMembers{}, Suppliers: noSuppliers{}, HeldRows: noHeldRows{}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	// The company itself is Identity's; inventory rows hang off it.
	tenantID := ids.NewV7()
	s, err := slug.New("inv-" + tenantID.String()[24:])
	if err != nil {
		t.Fatalf("slug: %v", err)
	}
	addr, err := email.New("admin@inv.test")
	if err != nil {
		t.Fatalf("email: %v", err)
	}
	company, err := tenant.New(tenancy.ID(tenantID.String()), s, "Inv Pharma Pvt Ltd", "Inv", addr, time.Now())
	if err != nil {
		t.Fatalf("tenant.New: %v", err)
	}
	if err := identityadapters.NewTenantRepository(pool, tx).Add(t.Context(), company); err != nil {
		t.Fatalf("add tenant: %v", err)
	}

	tokens := fakeTokens{}
	member := func() string {
		id := ids.NewV7().String()
		p := permission.IdentityPermissions.Inventory
		tokens[id] = &tokenclaims.Claims{
			RegisteredClaims: jwtv5.RegisteredClaims{Subject: ids.NewV7().String()},
			TenantID:         tenantID.String(), TenantSlug: s.String(), MembershipID: id,
			Permissions:   []string{p.Catalog.Manage, p.Stock.Manage, p.Stock.Approve},
			SecurityStamp: "stamp", FamilyID: ids.NewV7().String(),
		}
		return id
	}
	mux := http.NewServeMux()
	inventoryports.AddRoutes(mux, log, service.NewApplication(pool, tx, n), tokens, freshStamps{}, nil, nil)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	handlers := service.NewEventHandlers(pool, tx, n, noRescan{}, log)
	c := component{url: srv.URL, tenantID: tenantID, rateID: ids.NewV7().String(), asker: member(), approver: member()}
	c.on = func(t *testing.T, name string, event any) {
		t.Helper()
		for _, h := range handlers {
			if h.HandlerName() == name {
				if err := h.Handle(tenancy.WithID(t.Context(), tenancy.ID(tenantID.String())), event); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				return
			}
		}
		t.Fatalf("no handler %s", name)
	}

	// The company settings announce the GST rate list the products pick from.
	policy := commercepolicy.Default()
	policy.Tax.GSTRates = []commercepolicy.GSTRate{{
		ID: c.rateID, RateBps: 1800, Label: "GST 18%", ConfirmedBy: "A. Mehta (CA)", ConfirmedOn: "2026-10-30", Active: true,
	}}
	c.on(t, subscribers.HandlerPolicyChanged, &companysettingsevents.PolicyChangedV1{
		TenantIDClaim: tenantID, Version: 1, Policy: policy, OccurredAtUTC: time.Now(),
	})
	return c
}

func (c component) call(t *testing.T, method, token, path string, body any, want int) map[string]any {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		reader = strings.NewReader(string(raw))
	}
	req, err := http.NewRequestWithContext(t.Context(), method, c.url+"/api/v1/inventory/"+path, reader)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != want {
		t.Fatalf("%s %s: status %d want %d: %s", method, path, resp.StatusCode, want, raw)
	}
	out := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
	}
	return out
}

// stockedBatch is the journey every other one starts from: a product, its batch, and units received.
func (c component) stockedBatch(t *testing.T, units int) (productID, batchID string) {
	t.Helper()
	productID, _ = c.call(t, http.MethodPost, c.asker, "products", map[string]any{
		"sku": "PCM-500", "name": "Paracetamol 500", "dosage_form": "tablet", "pack_size": "10x10",
		"hsn_code": "30049099", "gst_rate_id": c.rateID,
	}, http.StatusCreated)["product_id"].(string)
	batchID, _ = c.call(t, http.MethodPost, c.asker, "products/"+productID+"/batches", map[string]any{
		"batch_number": "B1", "manufacture_date": time.Now().UTC().AddDate(-1, 0, 0).Format(time.RFC3339),
		"expiry_month":      time.Now().UTC().AddDate(2, 0, 0).Format("2006-01"),
		"manufacturer_name": "Acme", "manufacturing_licence_number": "ML-1",
		"mrp_paise": 25000, "purchase_price_paise": 18000,
	}, http.StatusCreated)["batch_id"].(string)
	id, _ := c.call(t, http.MethodPost, c.asker, "adjustment-requests",
		map[string]any{"batch_id": batchID, "type": "inbound", "quantity": units, "reason": "opening stock"}, http.StatusCreated)["id"].(string)
	c.call(t, http.MethodPost, c.approver, "adjustment-requests/"+id+"/approve", nil, http.StatusOK)
	return productID, batchID
}

func (c component) assertStock(t *testing.T, batchID string, onHand, reserved float64) {
	t.Helper()
	b := c.call(t, http.MethodGet, c.asker, "batches/"+batchID, nil, http.StatusOK)
	if b["quantity_on_hand"] != onHand || b["quantity_reserved"] != reserved {
		t.Fatalf("batch: on hand %v reserved %v, want %v and %v: %v", b["quantity_on_hand"], b["quantity_reserved"], onHand, reserved, b)
	}
}

func TestComponent_AWriteOffIsAskedByOneMemberAndApprovedByAnother(t *testing.T) {
	t.Parallel()
	c := newComponent(t)
	_, batchID := c.stockedBatch(t, 10)
	// Only quarantined units can be written off.
	c.call(t, http.MethodPost, c.asker, "batches/"+batchID+"/movements",
		map[string]any{"type": "quarantine", "quantity": 3, "reason": "broken strips"}, http.StatusCreated)

	id, _ := c.call(t, http.MethodPost, c.asker, "adjustment-requests",
		map[string]any{"batch_id": batchID, "type": "write_off", "quantity": 3, "reason": "broken strips"}, http.StatusCreated)["id"].(string)
	c.assertStock(t, batchID, 10, 0)
	c.call(t, http.MethodPost, c.approver, "adjustment-requests/"+id+"/approve", nil, http.StatusOK)
	c.assertStock(t, batchID, 7, 0)
}

func TestComponent_AStockCountPostsTheDifference(t *testing.T) {
	t.Parallel()
	c := newComponent(t)
	_, batchID := c.stockedBatch(t, 10)

	id, _ := c.call(t, http.MethodPost, c.asker, "stock-counts", map[string]any{}, http.StatusCreated)["id"].(string)
	one := "stock-counts/" + id
	c.call(t, http.MethodPut, c.asker, one+"/lines",
		map[string]any{"lines": []any{map[string]any{"batch_id": batchID, "counted": 8}}}, http.StatusOK)
	c.call(t, http.MethodPost, c.asker, one+"/submissions", nil, http.StatusOK)
	c.call(t, http.MethodPost, c.approver, one+"/approve", nil, http.StatusOK)
	c.assertStock(t, batchID, 8, 0)
}

func TestComponent_AConfirmedOrderHoldsStockUntilItIsCancelled(t *testing.T) {
	t.Parallel()
	c := newComponent(t)
	productID, batchID := c.stockedBatch(t, 10)
	orderID := ids.NewV7().String()

	c.on(t, subscribers.HandlerReserveStock, &ordersevents.OrderConfirmedV1{
		OrderID: orderID, TenantIDClaim: c.tenantID, ReservationRequestID: ids.NewV7().String(),
		Items:          []ordersevents.OrderLineItem{{ProductID: productID, SKU: "PCM-500", Quantity: 4}},
		ConfirmedAtUTC: time.Now(), ConfirmedByMembershipID: c.asker,
	})
	c.assertStock(t, batchID, 10, 4)
	pick := c.call(t, http.MethodGet, c.asker, "orders/"+orderID+"/picking-lines", nil, http.StatusOK)
	lines, _ := pick["items"].([]any)
	if len(lines) != 1 {
		t.Fatalf("picking list: %v", pick)
	}
	if l, _ := lines[0].(map[string]any); l["product_name"] != "Paracetamol 500" || l["batch_number"] != "B1" || l["quantity"] != 4.0 {
		t.Fatalf("picking line: %v", l)
	}
	c.on(t, subscribers.HandlerReleaseStock, &ordersevents.OrderCancelledV1{
		OrderID: orderID, TenantIDClaim: c.tenantID, Reason: "buyer withdrew",
		CancelledAtUTC: time.Now(), CancelledByMembership: c.asker,
	})
	c.assertStock(t, batchID, 10, 0)
}

// A movement made in error is taken back once, through the approval the original needed (PBI-87c).
func TestComponent_AMovementAndAPostedCountAreReversedAfterApproval(t *testing.T) {
	t.Parallel()
	c := newComponent(t)
	productID, batchID := c.stockedBatch(t, 10)
	ledger := func() map[string]any {
		items, _ := c.call(t, http.MethodGet, c.asker, "batches/"+batchID+"/movements", nil, http.StatusOK)["items"].([]any)
		newest, _ := items[0].(map[string]any)
		return newest
	}

	// A quarantine is undone at once.
	c.call(t, http.MethodPost, c.asker, "batches/"+batchID+"/movements",
		map[string]any{"type": "quarantine", "quantity": 3, "reason": "broken strips"}, http.StatusCreated)
	held := ledger()
	if held["reversible"] != true {
		t.Fatalf("a quarantine can be reversed: %v", held)
	}
	path := "movements/" + held["id"].(string) + "/reversals"
	done := c.call(t, http.MethodPost, c.asker, path, map[string]any{"reason": "wrong batch"}, http.StatusCreated)
	if done["movement_id"] == nil || done["request_id"] != nil {
		t.Fatalf("a quarantine needs no approval: %v", done)
	}
	if row := ledger(); row["reverses_movement_id"] != held["id"] {
		t.Fatalf("the ledger names what was reversed: %v", row)
	}
	c.call(t, http.MethodPost, c.asker, path, map[string]any{"reason": "again"}, http.StatusConflict)

	// A posted count's adjustment waits for a second person.
	count := "stock-counts/" + c.call(t, http.MethodPost, c.asker, "stock-counts", map[string]any{}, http.StatusCreated)["id"].(string)
	c.call(t, http.MethodPut, c.asker, count+"/lines",
		map[string]any{"lines": []any{map[string]any{"batch_id": batchID, "counted": 8}}}, http.StatusOK)
	c.call(t, http.MethodPost, c.asker, count+"/submissions", nil, http.StatusOK)
	c.call(t, http.MethodPost, c.approver, count+"/approve", nil, http.StatusOK)
	if got := c.call(t, http.MethodGet, c.asker, count, nil, http.StatusOK); got["reversible"] != true {
		t.Fatalf("a posted count that moved stock can be reversed: %v", got)
	}
	requests, _ := c.call(t, http.MethodPost, c.asker, count+"/reversals", map[string]any{"reason": "counted the wrong shelf"}, http.StatusCreated)["request_ids"].([]any)
	if len(requests) != 1 {
		t.Fatalf("one request for the one adjustment: %v", requests)
	}
	c.assertStock(t, batchID, 8, 0)
	c.call(t, http.MethodPost, c.asker, count+"/reversals", map[string]any{"reason": "again"}, http.StatusConflict)
	one := "adjustment-requests/" + requests[0].(string)
	asked := c.call(t, http.MethodGet, c.approver, one, nil, http.StatusOK)
	if original, _ := asked["reverses_movement"].(map[string]any); asked["type"] != "reversal" || original["type"] != "adjustment" {
		t.Fatalf("the approver sees what is reversed: %v", asked)
	}
	approved := c.call(t, http.MethodPost, c.approver, one+"/approve", nil, http.StatusOK)
	c.assertStock(t, batchID, 10, 0)
	if approved["reversible"] != false {
		t.Fatalf("a reversal is not reversed again: %v", approved)
	}

	// The product's ledger and the company register say the same.
	for _, list := range []string{"products/" + productID + "/movements", "movements"} {
		items, _ := c.call(t, http.MethodGet, c.asker, list, nil, http.StatusOK)["items"].([]any)
		for _, item := range items {
			if row := item.(map[string]any); row["id"] == held["id"] && row["reversible"] != false {
				t.Fatalf("%s offers to reverse a reversed movement: %v", list, row)
			}
		}
	}
}
