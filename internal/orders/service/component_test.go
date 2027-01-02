//go:build integration

// The module's component tests (ADR 0062): the application orders/service builds, its real routes and event
// subscribers on a real database, with the neighbours faked. One happy path per main journey; the rules
// are proven in domain and app, the SQL in adapters.

// arch-test:no-timeout-needed — every request and router runs on t.Context(); the waits are bounded.
// arch-test:no-synctest — the router and forwarder block on real Postgres, which synctest cannot fake.

package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	dispatchevents "github.com/leadkart/leadkart-go/internal/dispatch/integrationevents"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	ordersservice "github.com/leadkart/leadkart-go/internal/orders/service"
)

var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	// The host's registry seals the list specs before it serves (ADR 0089).
	for _, s := range ordersports.ListSpecs() {
		listquery.Seal(s)
	}
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) { sharedPG = c })
	if code == 0 {
		if err := goleak.Find(pgtest.GoleakOptions()...); err != nil {
			fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
			code = 1
		}
	}
	os.Exit(code)
}

func TestComponent_QuotationBecomesADeliveredAndPaidOrder(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	owner := s.token(uuid.NewString(), 0)

	var quoted ordersports.CreateQuotationResponse
	s.call(t, owner, http.MethodPost, "/api/v1/orders/quotations", s.quote(0), http.StatusCreated, &quoted)
	var approved ordersports.ApproveQuotationResponse
	s.call(t, owner, http.MethodPost, "/api/v1/orders/quotations/"+quoted.QuotationID+"/approve", nil, http.StatusOK, &approved)
	orderPath := "/api/v1/orders/orders/" + approved.OrderID

	s.call(t, owner, http.MethodPost, orderPath+"/confirm", ordersports.ConfirmOrderRequest{}, http.StatusOK, nil)
	s.waitForOrder(t, owner, orderPath, "stock held", func(o ordersports.OrderDto) bool { return o.StockState == "held" })
	s.call(t, owner, http.MethodPost, orderPath+"/pack",
		ordersports.PackOrderRequest{CarrierName: "DTDC", BoxCount: 1, WeightGrams: 500}, http.StatusOK, nil)
	invoiced := s.waitForOrder(t, owner, orderPath, "the invoice of the packed order",
		func(o ordersports.OrderDto) bool { return o.InvoiceID != "" })

	// Dispatch asks, Inventory ships, the courier delivers.
	orderID, note, attempt := uuid.MustParse(approved.OrderID), uuid.New(), uuid.New()
	publish(t, s, dispatchevents.Topic, dispatchevents.ConsignmentDispatchRequestedV1{
		TenantIDClaim: s.tenant, OrderID: orderID, ConsignmentNoteID: note, AttemptID: attempt,
		DocketNumber: "D1", RequestedByMembership: uuid.New(), OccurredAtUTC: time.Now().UTC(),
	})
	s.waitForOrder(t, owner, orderPath, "the dispatch to start", func(o ordersports.OrderDto) bool { return o.State == "dispatching" })
	publish(t, s, inventoryevents.Topic, inventoryevents.OrderStockShippedV1{
		TenantIDClaim: s.tenant, OrderID: orderID, AttemptID: attempt, BatchCount: 1,
		ShippedByMembership: uuid.New(), OccurredAtUTC: time.Now().UTC(),
	})
	s.waitForOrder(t, owner, orderPath, "the order dispatched", func(o ordersports.OrderDto) bool { return o.State == "dispatched" })
	publish(t, s, dispatchevents.Topic, dispatchevents.ConsignmentDeliveredV1{
		TenantIDClaim: s.tenant, OrderID: orderID, ConsignmentNoteID: note,
		DeliveredAtUTC: time.Now().UTC(), TransitionedByMembership: uuid.New(), OccurredAtUTC: time.Now().UTC(),
	})
	s.waitForOrder(t, owner, orderPath, "the order delivered", func(o ordersports.OrderDto) bool { return o.State == "delivered" })
	publish(t, s, dispatchevents.Topic, dispatchevents.ConsignmentDeliveryCorrectedV1{
		TenantIDClaim: s.tenant, OrderID: orderID, ConsignmentNoteID: note,
		CorrectedByMembership: uuid.New(), OccurredAtUTC: time.Now().UTC(),
	})
	s.waitForOrder(t, owner, orderPath, "the delivery taken back", func(o ordersports.OrderDto) bool { return o.State == "dispatched" })
	publish(t, s, dispatchevents.Topic, dispatchevents.ConsignmentDeliveredV1{
		TenantIDClaim: s.tenant, OrderID: orderID, ConsignmentNoteID: note,
		DeliveredAtUTC: time.Now().UTC(), TransitionedByMembership: uuid.New(), OccurredAtUTC: time.Now().UTC(),
	})
	s.waitForOrder(t, owner, orderPath, "the order delivered again", func(o ordersports.OrderDto) bool { return o.State == "delivered" })

	receivable := "/api/v1/orders/receivables/" + invoiced.InvoiceID
	var due ordersports.ReceivableDetailDto
	waitFor(t, "the invoice's receivable", func() bool { return s.try(t, owner, receivable, &due) })
	s.call(t, owner, http.MethodPost, "/api/v1/orders/receipts", ordersports.RecordReceiptRequest{
		CustomerLeadID: s.lead, AmountPaise: due.OutstandingPaise, Method: "upi", ReceivedOn: today(),
		Applications: []ordersports.ApplicationLineDto{{TargetKind: "invoice", TargetID: invoiced.InvoiceID, AmountPaise: due.OutstandingPaise}},
	}, http.StatusCreated, nil)
	s.call(t, owner, http.MethodGet, receivable, nil, http.StatusOK, &due)
	if due.OutstandingPaise != 0 {
		t.Fatalf("outstanding after the receipt = %d, want 0", due.OutstandingPaise)
	}

	// The invoice is on the sales register and in the month's returns: intra-state, to an unregistered buyer.
	report := func(path, query string) []map[string]any {
		var out struct {
			Rows []map[string]any `json:"rows"`
		}
		s.call(t, owner, http.MethodGet, "/api/v1/orders/reports/"+path+query, nil, http.StatusOK, &out)
		return out.Rows
	}
	if rows := report("sales-registers", "?from="+today()+"&to="+today()); len(rows) != 1 || rows[0]["document"] != "Invoice" {
		t.Fatalf("sales register %v, want the invoice", rows)
	}
	// The reports tie to the same totals: lines to the register, collections to the receipt.
	period := "?from=" + today() + "&to=" + today()
	register, lines := report("sales-registers", period)[0], report("sales-lines", period)
	var lineTotal float64
	for _, l := range lines {
		lineTotal += l["total"].(float64)
	}
	if want := register["total"].(float64) - register["round_off"].(float64); len(lines) == 0 || lineTotal != want {
		t.Errorf("sales lines %v total %v, want the register's %v", lines, lineTotal, want)
	}
	if rows := report("collections", period); len(rows) != 1 || rows[0]["amount"] != rows[0]["applied"] {
		t.Errorf("collections %v, want the one applied receipt", rows)
	}
	for _, path := range []string{"receivable-ageings", "cheque-bounces", "discounts-write-offs"} {
		if rows := report(path, period); len(rows) != 0 {
			t.Errorf("%s: %v, want none", path, rows)
		}
	}
	report("sales-batches", period)
	report("scheduled-drug-sales", period)
	day, err := time.Parse(time.DateOnly, today())
	if err != nil {
		t.Fatal(err)
	}
	first := day.AddDate(0, 0, 1-day.Day())
	month := "?from=" + first.Format(time.DateOnly) + "&to=" + first.AddDate(0, 1, -1).Format(time.DateOnly)
	for section, want := range map[string]int{"b2cs": 1, "hsn-b2c": 1, "docs": 1, "b2b": 0} {
		if rows := report("gstr-1-returns", month+"&section="+section); len(rows) != want {
			t.Errorf("GSTR-1 %s: %v, want %d rows", section, rows, want)
		}
	}
	if len(report("gstr-1-returns", month)) == 0 {
		t.Error("GSTR-1 summary, the default section, is empty")
	}
	if got, answer := s.send(t, owner, http.MethodGet, "/api/v1/orders/reports/gstr-3b-returns"+month, nil); got != http.StatusOK ||
		!bytes.Contains(answer, []byte("(a) Outward taxable supplies")) {
		t.Errorf("GSTR-3B: %d %s", got, answer)
	}
	for path, query := range map[string]string{"gstr-1-returns": "&section=b2cs&sort=taxable:desc", "gstr-3b-returns": "&sort=taxable:desc"} {
		var sorted struct {
			Sort struct {
				Key string `json:"key"`
			} `json:"sort"`
		}
		s.call(t, owner, http.MethodGet, "/api/v1/orders/reports/"+path+month+query, nil, http.StatusOK, &sorted)
		if sorted.Sort.Key != "taxable" {
			t.Errorf("%s sorted by taxable answers sort %q", path, sorted.Sort.Key)
		}
	}
	// a column another section has
	s.call(t, owner, http.MethodGet, "/api/v1/orders/reports/gstr-1-returns"+month+"&section=b2cs&sort=hsn:asc", nil, http.StatusBadRequest, nil)
}

func TestComponent_DiscountBeyondTheSellersLimitIsApprovedByTheOwner(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	owner, rep := s.token(uuid.NewString(), 0), s.token(uuid.NewString(), 40)

	var quoted ordersports.CreateQuotationResponse
	s.call(t, rep, http.MethodPost, "/api/v1/orders/quotations", s.quote(4000), http.StatusCreated, &quoted)
	quotationPath := "/api/v1/orders/quotations/" + quoted.QuotationID
	s.call(t, rep, http.MethodPost, quotationPath+"/approve", nil, http.StatusConflict, nil)

	var asked ordersports.CreatedIDResponse
	s.call(t, rep, http.MethodPost, quotationPath+"/discount-approvals",
		ordersports.RequestDiscountApprovalRequest{Reason: "festival stock clearance"}, http.StatusCreated, &asked)
	s.call(t, owner, http.MethodPost, "/api/v1/orders/approvals/"+asked.ID+"/approve", struct{}{}, http.StatusOK, nil)

	var approved ordersports.ApproveQuotationResponse
	s.call(t, rep, http.MethodPost, quotationPath+"/approve", nil, http.StatusOK, &approved)
	if approved.OrderID == "" {
		t.Fatal("no order from the approved quotation")
	}
}

func TestComponent_ThePartysPriceListSetsTheQuotedRate(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	owner := s.token(uuid.NewString(), 0)
	const lists = "/api/v1/orders/price-lists"

	var list struct {
		ID      string `json:"id"`
		Version int64  `json:"version"`
	}
	s.call(t, owner, http.MethodPost, lists,
		map[string]any{"name": "Party rates", "tier": "party", "customer_lead_id": s.lead, "valid_from": today()}, http.StatusCreated, &list)
	s.call(t, owner, http.MethodPut, lists+"/"+list.ID+"/items",
		map[string]any{"items": []map[string]any{{"product_id": s.product, "rate_paise": 7700}}, "expected_version": list.Version}, http.StatusOK, &list)
	s.call(t, owner, http.MethodPost, lists+"/"+list.ID+"/activations", map[string]any{"expected_version": list.Version}, http.StatusOK, nil)

	var quoted ordersports.CreateQuotationResponse
	s.call(t, owner, http.MethodPost, "/api/v1/orders/quotations", s.quote(0), http.StatusCreated, &quoted)
	var got ordersports.QuotationDto
	s.call(t, owner, http.MethodGet, "/api/v1/orders/quotations/"+quoted.QuotationID, nil, http.StatusOK, &got)
	if line := got.Items[0]; line.UnitSalePaise != 7700 || line.PriceSource != list.ID {
		t.Fatalf("line rate %d from %q, want 7700 from the list %s", line.UnitSalePaise, line.PriceSource, list.ID)
	}
}

// stack is the module served over HTTP with its subscribers running.
type stack struct {
	url     string
	pool    *pgxpool.Pool
	tx      *pg.Transactor
	tenant  uuid.UUID
	lead    string
	product string
	tokens  tokens
}

func newStack(t *testing.T) *stack {
	t.Helper()
	pool := sharedPG.Pool(t)
	tx := pg.NewTransactor(pool)
	log := slog.New(slog.DiscardHandler)
	s := &stack{pool: pool, tx: tx, tenant: uuid.Must(uuid.NewV7()), lead: uuid.NewString(), product: uuid.NewString(), tokens: tokens{}}
	platform := ordersservice.Platform{Pool: pool, Tx: tx, Log: log}
	neighbours := ordersservice.Neighbours{
		Team: fakeTeam{}, MemberNames: fakeTeam{}, TargetPeople: unasked{},
		Leads: fakeLeads{}, Customers: fakeLeads{}, Prices: fakeCatalog{},
		SKUs:  fakeCatalog{},
		Stock: fakeStock{}, HeldGaps: fakeStock{}, SupplyStates: fakeParties{}, InvoiceParties: fakeParties{},
		CustomerKeys: unasked{}, BatchProducts: unasked{}, TargetProducts: unasked{}, BankAccounts: unasked{}, HeldRows: unasked{},
		CompanyGSTIN: fakeParties{},
	}

	application := ordersservice.NewApplication(platform, neighbours)
	mux := http.NewServeMux()
	ordersports.AddRoutes(mux, log, application, s.tokens, freshStamps{}, tablehttp.NewExporter(log, time.Now), nil)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	s.url = server.URL

	handlers := ordersservice.NewSubscribers(platform, neighbours)
	runEvents(t, pool, log, append(handlers, s.inventoryReserves()))
	return s
}

// inventoryReserves stands in for Inventory: every confirmed order's stock is held, from one batch per product.
func (s *stack) inventoryReserves() cqrs.EventHandler {
	return cqrs.NewEventHandler("component_test_inventory", func(ctx context.Context, ev *ordersevents.OrderConfirmedV1) error {
		answer := inventoryevents.OrderStockReservedV1{
			TenantIDClaim: ev.TenantIDClaim, OrderID: uuid.MustParse(ev.OrderID),
			ReservationRequestID: uuid.MustParse(ev.ReservationRequestID), ReservedAtUTC: time.Now().UTC(),
		}
		for _, item := range ev.Items {
			answer.Allocations = append(answer.Allocations, inventoryevents.ReservedAllocation{
				ProductID: uuid.MustParse(item.ProductID), BatchID: uuid.New(), BatchNumber: "B1",
				ExpiryMonth: "2099-12", MRPPaise: 10000, Quantity: int64(item.Quantity),
			})
		}
		return s.tx.WithinTxPgxTenant(ctx, tenancy.ID(s.tenant.String()), func(ctx context.Context, tx pgx.Tx) error {
			return messaging.PublishOutbox(ctx, tx, inventoryevents.Topic, s.tenant, []inventoryevents.OrderStockReservedV1{answer})
		})
	})
}

// publish writes another module's event to the outbox, as that module does.
func publish[E messaging.OutboxEvent](t *testing.T, s *stack, topic string, ev E) {
	t.Helper()
	err := s.tx.WithinTxPgxTenant(t.Context(), tenancy.ID(s.tenant.String()), func(ctx context.Context, tx pgx.Tx) error {
		return messaging.PublishOutbox(ctx, tx, topic, s.tenant, []E{ev})
	})
	if err != nil {
		t.Fatalf("publish on %s: %v", topic, err)
	}
}

// runEvents forwards the outbox to a router hosting handlers, as cmd/worker does, until the test ends.
func runEvents(t *testing.T, pool *pgxpool.Pool, log *slog.Logger, handlers []cqrs.EventHandler) {
	t.Helper()
	wlog := watermill.NewSlogLogger(log)
	pubsub := messaging.NewPubSub(wlog)
	router, err := messaging.NewRouter(messaging.Deps{
		Subscriber: pubsub, Publisher: pubsub, Logger: log,
		IdempotencyInbox: messaging.NewIdempotentReceiver(pool),
		AuditWriter:      audit.NewWriter(pool, log, time.Now),
		DeadLetters:      messaging.NewDeadLetterWriter(pool, log, time.Now, nil),
		CloseTimeout:     2 * time.Second,
		Retry:            messaging.RetryConfig{MaxRetries: 3, InitialInterval: 50 * time.Millisecond, MaxInterval: 500 * time.Millisecond, Multiplier: 2},
	})
	if err != nil {
		t.Fatalf("router: %v", err)
	}
	processor, err := messaging.NewEventProcessor(router.RawRouter(), pubsub, wlog)
	if err != nil {
		t.Fatalf("event processor: %v", err)
	}
	for _, h := range handlers {
		if err := router.AddCqrsHandler(processor, h); err != nil {
			t.Fatalf("add handler: %v", err)
		}
	}
	forwarder, err := messaging.NewOutboxForwarder(pool, pubsub, wlog)
	if err != nil {
		t.Fatalf("forwarder: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 2)
	// The router subscribes first: the pubsub keeps nothing for a handler that is not there yet.
	go func() { done <- router.Run(ctx) }()
	select {
	case <-router.Running():
	case <-time.After(10 * time.Second):
		t.Fatal("router did not start")
	}
	go func() { done <- forwarder.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		for range 2 {
			if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("events: %v", err)
			}
		}
		_ = forwarder.Close()
		_ = pubsub.Close()
	})
}

// quote is ten units of the stack's product for its customer, at discountBps off the list rate.
func (s *stack) quote(discountBps int32) ordersports.CreateQuotationRequest {
	return ordersports.CreateQuotationRequest{
		CustomerLeadID: s.lead,
		Items:          []ordersports.QuotationLineRequest{{ProductID: s.product, Quantity: 10, DiscountBps: discountBps}},
	}
}

// token signs a member of the stack's company in, at rank (0 is the owner), with every Orders permission the journeys use.
func (s *stack) token(membershipID string, rank int) string {
	p := permission.IdentityPermissions.Orders
	perms := []string{
		p.Quotations.Read, p.Quotations.Manage, p.Quotations.ReadAll,
		p.Orders.Read, p.Orders.Manage, p.Orders.ReadAll,
		p.Payments.Read, p.Payments.Record, p.Invoices.Read, p.PriceLists.Read, p.PriceLists.Write,
		permission.IdentityPermissions.Reports.Sales.View, permission.IdentityPermissions.Reports.GST.View,
	}
	if rank == 0 {
		perms = append(perms, p.Discounts.Approve, p.Cheques.Reconcile)
	}
	token := "token-" + membershipID
	s.tokens[token] = tokenclaims.Claims{
		RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()},
		TenantID:         s.tenant.String(), MembershipID: membershipID, SecurityStamp: "stamp", FamilyID: uuid.NewString(), Permissions: perms, Rank: &rank,
	}
	return token
}

// send makes one request and answers its status and body.
func (s *stack) send(t *testing.T, token, method, path string, body any) (int, []byte) {
	t.Helper()
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, s.url+path, payload)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Command-Id", uuid.NewString())
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	answer, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, answer
}

// call sends one request, requires the status and decodes the answer into out (when not nil).
func (s *stack) call(t *testing.T, token, method, path string, body any, status int, out any) {
	t.Helper()
	got, answer := s.send(t, token, method, path, body)
	if got != status {
		t.Fatalf("%s %s: %d %s, want %d", method, path, got, answer, status)
	}
	if out != nil {
		if err := json.Unmarshal(answer, out); err != nil {
			t.Fatalf("%s %s: %v %s", method, path, err, answer)
		}
	}
}

// try reads path into out once it answers 200.
func (s *stack) try(t *testing.T, token, path string, out any) bool {
	t.Helper()
	status, answer := s.send(t, token, http.MethodGet, path, nil)
	return status == http.StatusOK && json.Unmarshal(answer, out) == nil
}

func (s *stack) waitForOrder(t *testing.T, token, path, what string, ok func(ordersports.OrderDto) bool) ordersports.OrderDto {
	t.Helper()
	var got ordersports.OrderDto
	waitFor(t, what, func() bool {
		got = ordersports.OrderDto{}
		s.call(t, token, http.MethodGet, path, nil, http.StatusOK, &got)
		return ok(got)
	})
	return got
}

// today is the business date in India, where the invoice was dated.
func today() string {
	return time.Now().In(time.FixedZone("IST", 19800)).Format(time.DateOnly)
}

// waitFor polls until the asynchronous steps have run; the slack absorbs full-suite load.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond) // arch-test:wait-justified — poll interval inside the deadline-bounded loop
	}
}

// ----- the neighbours, faked -----

// unasked stands in for what no journey here asks a neighbour: a call panics on the nil interface.
type unasked struct {
	targetplan.MemberLister
	targetplan.Products
	orderscommand.CustomerKeyReader
	orderscommand.BatchProductReader
	orderscommand.BankAccountReader
	orderscommand.HeldRowReader
}

// fakeTeam is Identity: nobody reports to anybody, and every member is named.
type fakeTeam struct{}

func (fakeTeam) Subtree(_ context.Context, _ tenancy.ID, root string) ([]hierarchy.Node, error) {
	return []hierarchy.Node{{ID: root}}, nil
}

func (fakeTeam) MemberNames(_ context.Context, _ tenancy.ID, ids []string) (map[string]string, error) {
	names := map[string]string{}
	for _, id := range ids {
		names[id] = "A member"
	}
	return names, nil
}

// fakeLeads is CRM: every lead is a customer with no assignee.
type fakeLeads struct{}

func (fakeLeads) LeadIDsAssignedTo(context.Context, tenancy.ID, []string) ([]string, error) {
	return nil, nil
}

func (fakeLeads) AssigneeOf(context.Context, tenancy.ID, string) (assignee string, found bool, err error) {
	return "", true, nil
}

func (fakeLeads) Contacts(_ context.Context, _ tenancy.ID, ids []string) (map[string]leadcontact.Contact, error) {
	out := map[string]leadcontact.Contact{}
	for _, id := range ids {
		out[id] = leadcontact.Contact{Name: "Asha Pharma", City: "Jaipur", PhoneE164: "+919829011111"}
	}
	return out, nil
}

func (fakeLeads) SearchByGSTIN(context.Context, tenancy.ID, string, int) ([]string, error) {
	return nil, nil
}

func (fakeLeads) SearchByNameAssignedTo(context.Context, tenancy.ID, string, []string, int) ([]string, error) {
	return nil, nil
}

func (fakeLeads) SearchByGSTINAssignedTo(context.Context, tenancy.ID, string, []string, int) ([]string, error) {
	return nil, nil
}

func (fakeLeads) SearchByName(context.Context, tenancy.ID, string, int) ([]string, error) {
	return nil, nil
}

func (fakeLeads) SearchByPhone(context.Context, tenancy.ID, string, int) ([]string, error) {
	return nil, nil
}

func (fakeLeads) SearchByPhoneAssignedTo(context.Context, tenancy.ID, string, []string, int) ([]string, error) {
	return nil, nil
}

func (fakeCatalog) ProductIDsBySKU(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

// fakeCatalog is Inventory's product master: list rate ₹90, MRP ₹100, GST 18%.
type fakeCatalog struct{}

func (fakeCatalog) CatalogPrices(_ context.Context, _ tenancy.ID, ids []string) (map[string]quotation.CatalogPrice, error) {
	out := map[string]quotation.CatalogPrice{}
	for _, id := range ids {
		out[id] = quotation.CatalogPrice{
			ProductID: id, SKU: "PCM-500", Name: "Paracetamol 500", HSN: "3004", Active: true,
			MrpPaise: 10000, DefaultSaleRatePaise: 9000, GstRateBps: 1800, GSTRateSet: true,
		}
	}
	return out, nil
}

// fakeStock is Inventory's held stock: complete and in date.
type fakeStock struct{}

func (fakeStock) HoldsUnsellableStock(context.Context, tenancy.ID, order.ID) (bool, error) {
	return false, nil
}

func (fakeStock) HeldBatchMissingForInvoice(context.Context, tenancy.ID, order.ID) (b orderscommand.HeldBatch, ok bool, err error) {
	return orderscommand.HeldBatch{}, false, nil
}

// fakeParties is Identity's company and CRM's customer, both in Rajasthan.
type fakeParties struct{}

func (fakeParties) Seller(_ context.Context, id tenancy.ID) (quotation.Seller, error) {
	return quotation.Seller{ID: id.String(), Name: "Seller Pharma", GSTState: "08", HasState: true}, nil
}

func (fakeParties) Buyer(_ context.Context, _ tenancy.ID, leadID string) (quotation.Buyer, error) {
	return quotation.Buyer{LeadID: leadID, Name: "Asha Pharma", State: "08"}, nil
}

func (fakeParties) SellerBlock(context.Context, tenancy.ID, time.Time) (invoice.Seller, error) {
	return invoice.Seller{
		LegalName: "Seller Pharma", StateCode: "08", GSTIN: "08ABCDE1234F1Z5",
		Licences: []invoice.Licence{{Number: "DL-1"}},
	}, nil
}

func (fakeParties) BuyerBlock(_ context.Context, _ tenancy.ID, leadID string) (invoice.Buyer, error) {
	return invoice.Buyer{LeadID: leadID, Name: "Asha Pharma", StateCode: "08"}, nil
}

func (fakeParties) PrintTerms(context.Context, tenancy.ID) (invoice.Payment, invoice.Terms, error) {
	return invoice.Payment{}, invoice.Terms{}, nil
}

func (fakeParties) CompanyGSTIN(context.Context, tenancy.ID) (string, error) {
	return "08ABCDE1234F1Z5", nil
}

// tokens verifies the bearer tokens the test signed in.
type tokens map[string]tokenclaims.Claims

func (v tokens) Verify(token string) (*tokenclaims.Claims, error) {
	c, ok := v[token]
	if !ok {
		return nil, errors.New("unknown token")
	}
	return &c, nil
}

type freshStamps struct{}

func (freshStamps) IsFresh(context.Context, string, string, string) (stampFresh, sessionCurrent bool, err error) {
	return true, true, nil
}
