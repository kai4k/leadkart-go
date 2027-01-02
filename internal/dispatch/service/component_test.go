//go:build integration

// Component tests of the Dispatch module (ADR 0062): the real routes and subscribers over the real
// schema, every neighbour a fake, one journey each.
//
// SQL-CONTRACT COVERAGE for this file (ADR 0062): none of its own — the SQL is proven in adapters/.
//
// arch-test:no-timeout-needed — per-test database clone + package-level `-timeout` bound execution.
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
	"strings"
	"testing"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/ports"
	"github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/dispatch/service"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) { sharedPG = c })
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil {
		fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

type fakeTokens map[string]*tokenclaims.Claims

func (f fakeTokens) Verify(token string) (*tokenclaims.Claims, error) {
	if c, ok := f[token]; ok {
		return c, nil
	}
	return nil, fmt.Errorf("unknown token")
}

type freshStamps struct{}

func (freshStamps) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

const (
	customerLead = "0198d3a4-0000-7000-8000-0000000000c1"
	customerName = "City Medicos"
	orderNumber  = "SO-1"
)

// fakeNeighbours answers for every other module: one customer, with an address, and no e-way block.
type fakeNeighbours struct{ shipment *command.Shipment }

func (f fakeNeighbours) OrderShipment(context.Context, tenancy.ID, string) (command.Shipment, error) {
	return *f.shipment, nil
}

func (fakeNeighbours) NumberDisplays(_ context.Context, _ tenancy.ID, orderIDs []string) (map[string]string, error) {
	out := map[string]string{}
	for _, id := range orderIDs {
		out[id] = orderNumber
	}
	return out, nil
}

func (fakeNeighbours) Contacts(_ context.Context, _ tenancy.ID, leadIDs []string) (map[string]leadcontact.Contact, error) {
	out := map[string]leadcontact.Contact{}
	for _, id := range leadIDs {
		if id == customerLead {
			out[id] = leadcontact.Contact{Name: customerName}
		}
	}
	return out, nil
}

func (fakeNeighbours) SearchByName(context.Context, tenancy.ID, string, int) ([]string, error) {
	return []string{customerLead}, nil
}

func (fakeNeighbours) SearchByNameAssignedTo(context.Context, tenancy.ID, string, []string, int) ([]string, error) {
	return []string{customerLead}, nil
}

func (fakeNeighbours) AddressFacts(context.Context, tenancy.ID, string) (command.AddressFacts, error) {
	return command.AddressFacts{Name: customerName, HasAddress: true, HasPincode: true}, nil
}

func (fakeNeighbours) EwayBlocks(context.Context, tenancy.ID) (bool, error) { return false, nil }

func (fakeNeighbours) OffsetMinutes(context.Context, tenancy.ID) (int, error) {
	return 330, nil
}

func (fakeNeighbours) Subtree(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	return nil, nil
}

func (fakeNeighbours) LeadIDsAssignedTo(context.Context, tenancy.ID, []string) ([]string, error) {
	return []string{customerLead}, nil
}

func (fakeNeighbours) AssigneeOf(context.Context, tenancy.ID, string) (string, bool, error) {
	return "", true, nil
}

func (fakeNeighbours) LeadOfOrder(context.Context, tenancy.ID, string) (string, bool, error) {
	return customerLead, true, nil
}

type component struct {
	url      string
	tenantID uuid.UUID
	// shipment is Orders' answer about every order; a new component's orders are packed.
	shipment *command.Shipment
	// packer is a member of the company holding the dispatch permissions and every order.
	packer string
	on     func(t *testing.T, handler string, event any)
	// attemptOf is the running dispatch attempt, which Orders echoes in its answer.
	attemptOf func(t *testing.T, noteID string) uuid.UUID
}

func newComponent(t *testing.T) component {
	t.Helper()
	pool := sharedPG.Pool(t)
	tx := pg.NewTransactor(pool)
	f := fakeNeighbours{shipment: &command.Shipment{AwaitsNote: true}}
	n := service.Neighbours{
		Numbers: f, Contacts: f, Customers: f, Addresses: f, EwayRule: f, BusinessDay: f,
		LeadTeam: f, LeadAssignments: f, OrderLeads: f, Shipments: f,
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	// The company itself is Identity's; consignment notes hang off it.
	tenantID := ids.NewV7()
	s, err := slug.New("dis-" + tenantID.String()[24:])
	if err != nil {
		t.Fatalf("slug: %v", err)
	}
	addr, err := email.New("admin@dis.test")
	if err != nil {
		t.Fatalf("email: %v", err)
	}
	company, err := tenant.New(tenancy.ID(tenantID.String()), s, "Dis Pharma Pvt Ltd", "Dis", addr, time.Now())
	if err != nil {
		t.Fatalf("tenant.New: %v", err)
	}
	if err := identityadapters.NewTenantRepository(pool, tx).Add(t.Context(), company); err != nil {
		t.Fatalf("add tenant: %v", err)
	}

	p := permission.IdentityPermissions
	packer := ids.NewV7().String()
	tokens := fakeTokens{packer: {
		RegisteredClaims: jwtv5.RegisteredClaims{Subject: ids.NewV7().String()},
		TenantID:         tenantID.String(), TenantSlug: s.String(), MembershipID: packer,
		Permissions:   []string{p.Dispatch.ConsignmentNotes.Read, p.Dispatch.ConsignmentNotes.Manage, p.Orders.Orders.ReadAll},
		SecurityStamp: "stamp", FamilyID: ids.NewV7().String(),
	}}
	mux := http.NewServeMux()
	ports.AddRoutes(mux, log, service.NewApplication(pool, tx, time.Now, n), tokens, freshStamps{}, nil, nil)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	handlers := service.NewEventHandlers(pool, tx, log)
	c := component{url: srv.URL, tenantID: tenantID, packer: packer, shipment: f.shipment}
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
	notes := adapters.NewConsignmentNoteRepository(pool, tx)
	c.attemptOf = func(t *testing.T, noteID string) uuid.UUID {
		t.Helper()
		note, err := notes.GetByID(t.Context(), tenancy.ID(tenantID.String()), consignmentnote.ID(noteID))
		if err != nil {
			t.Fatalf("read note: %v", err)
		}
		return uuid.MustParse(note.DispatchAttemptID())
	}
	return c
}

func (c component) call(t *testing.T, method, path string, body any, want int) map[string]any {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		reader = strings.NewReader(string(raw))
	}
	req, err := http.NewRequestWithContext(t.Context(), method, c.url+"/api/v1/dispatch/consignment-notes"+path, reader)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.packer)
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

func TestComponent_ANoteIsCreatedDispatchedAndDelivered(t *testing.T) {
	t.Parallel()
	c := newComponent(t)
	orderID := ids.NewV7()

	id, _ := c.call(t, http.MethodPost, "", map[string]any{
		"order_id": orderID.String(), "carrier_name": "BlueDart", "box_count": 2, "weight_grams": 1500,
	}, http.StatusCreated)["consignment_note_id"].(string)
	note := c.call(t, http.MethodGet, "?order_id="+orderID.String(), nil, http.StatusOK)
	if note["id"] != id || note["status"] != "pending" || note["customer_name"] != customerName {
		t.Fatalf("new note = %v, want %s pending for the order's customer", note, id)
	}

	if got := c.call(t, http.MethodPost, "/"+id+"/dispatch", map[string]any{"docket_number": "BDX-1"}, http.StatusOK); got["status"] != "dispatching" {
		t.Fatalf("status = %v, want dispatching until Orders answers", got["status"])
	}
	c.on(t, subscribers.HandlerOrderDispatched, &ordersevents.OrderDispatchedV1{
		OrderID: orderID, ConsignmentNoteID: uuid.MustParse(id), AttemptID: c.attemptOf(t, id),
		TenantIDClaim: c.tenantID, OccurredAtUTC: time.Now(),
	})
	c.call(t, http.MethodPost, "/"+id+"/in-transit", nil, http.StatusOK)
	c.call(t, http.MethodPost, "/"+id+"/delivered", nil, http.StatusOK)
	got := c.call(t, http.MethodGet, "/"+id, nil, http.StatusOK)
	if got["status"] != "delivered" || got["order_number_display"] != orderNumber || got["customer_name"] != customerName {
		t.Fatalf("delivered note = %v, want delivered and naming its order and customer", got)
	}
}

func TestComponent_APackedOrdersNoteFailsWhenTheOrderIsCancelled(t *testing.T) {
	t.Parallel()
	c := newComponent(t)
	orderID := ids.NewV7().String()

	c.on(t, subscribers.HandlerCreateConsignmentNote, &ordersevents.OrderPackedV1{
		OrderID: orderID, TenantIDClaim: c.tenantID, CustomerLeadID: customerLead, CarrierName: "BlueDart",
		BoxCount: 2, WeightGrams: 1500, PackedAtUTC: time.Now(), PackedByMembershipID: c.packer,
	})
	if got := c.call(t, http.MethodGet, "?order_id="+orderID, nil, http.StatusOK); got["status"] != "pending" {
		t.Fatalf("packed note = %v, want pending", got)
	}
	c.on(t, subscribers.HandlerOrderCancelled, &ordersevents.OrderCancelledV1{
		OrderID: orderID, TenantIDClaim: c.tenantID, PriorState: "packed", Reason: "buyer withdrew",
		CancelledAtUTC: time.Now(), CancelledByMembership: c.packer,
	})
	if got := c.call(t, http.MethodGet, "?order_id="+orderID, nil, http.StatusOK); got["status"] != "failed" {
		t.Fatalf("cancelled order's note = %v, want failed", got)
	}
}

func TestComponent_AFailedDeliveryIsSentAgainUnlessGoodsCameBack(t *testing.T) {
	t.Parallel()
	c := newComponent(t)
	orderID := ids.NewV7()
	body := map[string]any{"order_id": orderID.String(), "carrier_name": "BlueDart", "box_count": 2, "weight_grams": 1500}

	*c.shipment = command.Shipment{} // cancelled or unpacked: no note
	c.call(t, http.MethodPost, "", body, http.StatusConflict)
	*c.shipment = command.Shipment{AwaitsNote: true}
	id, _ := c.call(t, http.MethodPost, "", body, http.StatusCreated)["consignment_note_id"].(string)

	c.call(t, http.MethodPost, "/"+id+"/failed", map[string]any{"reason": "shop shut"}, http.StatusConflict) // not sent yet
	c.call(t, http.MethodPost, "/"+id+"/dispatch", map[string]any{"docket_number": "BDX-1"}, http.StatusOK)
	c.on(t, subscribers.HandlerOrderDispatched, &ordersevents.OrderDispatchedV1{
		OrderID: orderID, ConsignmentNoteID: uuid.MustParse(id), AttemptID: c.attemptOf(t, id),
		TenantIDClaim: c.tenantID, OccurredAtUTC: time.Now(),
	})
	c.call(t, http.MethodPost, "/"+id+"/failed", map[string]any{"reason": "shop shut"}, http.StatusOK)

	*c.shipment = command.Shipment{} // a credit note took goods back
	c.call(t, http.MethodPost, "/"+id+"/redispatch", map[string]any{"docket_number": "BDX-2"}, http.StatusConflict)
	*c.shipment = command.Shipment{OutAndUnreturned: true}
	got := c.call(t, http.MethodPost, "/"+id+"/redispatch", map[string]any{"docket_number": "BDX-2"}, http.StatusOK)
	if got["status"] != "dispatched" || got["docket_number"] != "BDX-2" {
		t.Fatalf("redispatched note = %v, want dispatched on BDX-2", got)
	}
}

func TestComponent_AWrongShipmentAndDeliveryAreCorrected(t *testing.T) {
	t.Parallel()
	c := newComponent(t)
	orderID := ids.NewV7()
	id, _ := c.call(t, http.MethodPost, "", map[string]any{
		"order_id": orderID.String(), "carrier_name": "BlueDart", "box_count": 2, "weight_grams": 1500,
	}, http.StatusCreated)["consignment_note_id"].(string)
	c.call(t, http.MethodPost, "/"+id+"/dispatch", map[string]any{"docket_number": "BDX-1"}, http.StatusOK)
	c.on(t, subscribers.HandlerOrderDispatched, &ordersevents.OrderDispatchedV1{
		OrderID: orderID, ConsignmentNoteID: uuid.MustParse(id), AttemptID: c.attemptOf(t, id),
		TenantIDClaim: c.tenantID, OccurredAtUTC: time.Now(),
	})
	c.call(t, http.MethodPost, "/"+id+"/delivered", nil, http.StatusOK)

	amend := map[string]any{"carrier_name": "DTDC", "docket_number": "DT-9", "reason": ""}
	c.call(t, http.MethodPost, "/"+id+"/shipment-amendments", amend, http.StatusUnprocessableEntity)
	amend["reason"] = "typed wrong"
	got := c.call(t, http.MethodPost, "/"+id+"/shipment-amendments", amend, http.StatusOK)
	if got["carrier_name"] != "DTDC" || got["docket_number"] != "DT-9" || got["correction_reason"] != "typed wrong" {
		t.Fatalf("amended note = %v", got)
	}

	correction := map[string]any{"from_status": "delivered", "reason": "not delivered"}
	*c.shipment = command.Shipment{Returned: true}
	c.call(t, http.MethodPost, "/"+id+"/status-corrections", correction, http.StatusConflict)
	*c.shipment = command.Shipment{}
	got = c.call(t, http.MethodPost, "/"+id+"/status-corrections", correction, http.StatusOK)
	if got["status"] != "dispatched" || got["delivered_at"] != nil {
		t.Fatalf("corrected note = %v, want dispatched", got)
	}
	c.call(t, http.MethodPost, "/"+id+"/status-corrections", correction, http.StatusConflict) // it moved since
}
