//go:build integration

// The module's component tests (ADR 0062): the application platform/service builds, its real routes and event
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
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/ports"
	"github.com/leadkart/leadkart-go/internal/platform/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/platform/service"
)

var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	// The host's registry seals the list specs before it serves (ADR 0089).
	for _, s := range ports.ListSpecs() {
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

const contactsPath = "/api/v1/platform/unverified-contacts"

func TestComponent_CalledContactIsSoldToACompany(t *testing.T) {
	t.Parallel()
	s := newStack(t, nil)
	op, buyer := s.operator(), s.buyer(uuid.NewString())

	var created ports.CreateUnverifiedContactResponse
	s.call(t, op, http.MethodPost, contactsPath, contactRequest("+919876543210"), http.StatusCreated, &created)
	contact := contactsPath + "/" + created.ID
	s.call(t, op, http.MethodPost, contact+"/calls", ports.LogVerificationCallRequest{Outcome: "no_answer", Notes: "rang out"}, http.StatusCreated, nil)
	s.call(t, buyer.token, http.MethodPost, contactsPath, contactRequest("+919876543211"), http.StatusForbidden, nil)
	s.call(t, op, http.MethodPost, contact+"/verify", ports.VerifyUnverifiedContactRequest{Tier: "standard", ConsentGiven: true}, http.StatusOK, nil)
	leadID := s.publishedLead(t, op, created.ID)

	s.entitle(t, op, buyer.tenant, 10)
	s.call(t, buyer.token, http.MethodPost, "/api/v1/marketplace/purchases", ports.RequestPurchaseBody{LeadID: uuid.NewString()}, http.StatusNotFound, nil)
	purchase := s.settled(t, buyer.token, s.request(t, buyer.token, leadID))
	if purchase.State != "confirmed" || purchase.LeadID != leadID {
		t.Errorf("purchase = %+v, want it confirmed on lead %s", purchase, leadID)
	}
	var wallet ports.LeadWalletResponse
	s.call(t, buyer.token, http.MethodGet, "/api/v1/lead-wallet", nil, http.StatusOK, &wallet)
	if wallet.AllowanceUsed != 1 || wallet.AllowanceLeft == nil || *wallet.AllowanceLeft != 9 {
		t.Errorf("wallet: used %d left %v, want 1 used and 9 left", wallet.AllowanceUsed, wallet.AllowanceLeft)
	}
	// a standard lead sells to several companies (ADR 0065): the next one still finds it
	other := s.buyer(uuid.NewString())
	if !s.listed(t, other.token, leadID) {
		t.Errorf("lead %s left the marketplace after one of its sales", leadID)
	}
}

// The allowance is checked again at the charge, after the slot is taken: with one unit and two requests in before either
// is charged, one is declined and its lead gets the slot back.
func TestComponent_PurchaseDeclinedReleasesTheSlot(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	s := newStack(t, release)
	op, buyer := s.operator(), s.buyer(uuid.NewString())
	var leadIDs []string
	for _, mobile := range []string{"+919876543220", "+919876543221"} {
		var created ports.CreateUnverifiedContactResponse
		s.call(t, op, http.MethodPost, contactsPath, contactRequest(mobile), http.StatusCreated, &created)
		s.call(t, op, http.MethodPost, contactsPath+"/"+created.ID+"/verify", ports.VerifyUnverifiedContactRequest{Tier: "standard", ConsentGiven: true}, http.StatusOK, nil)
		leadIDs = append(leadIDs, s.publishedLead(t, op, created.ID))
	}
	s.entitle(t, op, buyer.tenant, 1)

	first, second := s.request(t, buyer.token, leadIDs[0]), s.request(t, buyer.token, leadIDs[1])
	close(release)
	first, second = s.settled(t, buyer.token, first), s.settled(t, buyer.token, second)

	if first.State == "failed" {
		first, second = second, first
	}
	if first.State != "confirmed" || second.State != "failed" {
		t.Fatalf("purchases = %s and %s, want one confirmed and one failed", first.State, second.State)
	}
	var lead ports.CatalogueLeadDetailDto
	s.call(t, op, http.MethodGet, "/api/v1/platform/catalogue/leads/"+second.LeadID, nil, http.StatusOK, &lead)
	if lead.PurchaseCount != 0 {
		t.Errorf("purchase count = %d after a decline, want the slot released", lead.PurchaseCount)
	}
}

func TestComponent_UploadedBatchIsApprovedAndPublished(t *testing.T) {
	t.Parallel()
	s := newStack(t, nil)
	op := s.operator()
	row := func(name, mobile string) command.ImportContactRow {
		return command.ImportContactRow{
			ContactName: name, MobileE164: mobile, Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
			BusinessType: "PCD", MedicineSystem: "Allopathic", OrderValue: "Upto25000", BuyTimeline: "Within15Days",
		}
	}
	importID := uuid.New()
	var chunk struct {
		Results []bulkimport.RowResult `json:"results"`
	}
	s.call(t, op, http.MethodPost, contactsPath+"/bulk", bulkimport.Request[command.ImportContactRow]{
		ImportID: importID, FileName: "april.xlsx", LastChunk: true,
		Rows: []command.ImportContactRow{row("Upload One", "+919876543230"), row("Upload Two", "+919876543231")},
	}, http.StatusOK, &chunk)
	if len(chunk.Results) != 2 || chunk.Results[0].ID == "" || chunk.Results[1].ID == "" {
		t.Fatalf("chunk = %+v, want both created", chunk.Results)
	}

	s.call(t, op, http.MethodPost, "/api/v1/platform/contact-uploads/"+importID.String()+"/approvals",
		ports.ApproveUploadRequest{Tier: "priority", Reason: "trade fair list"}, http.StatusOK, nil)

	for _, r := range chunk.Results {
		leadID := s.publishedLead(t, op, r.ID)
		if !s.listed(t, op, leadID) {
			t.Errorf("lead %s of the approved upload is not in the marketplace", leadID)
		}
	}
}

// The mark reaches the published lead by event: it leaves the marketplace.
func TestComponent_DoNotContactTakesTheLeadOffTheMarketplace(t *testing.T) {
	t.Parallel()
	s := newStack(t, nil)
	op, buyer := s.operator(), s.buyer(uuid.NewString())
	var created ports.CreateUnverifiedContactResponse
	s.call(t, op, http.MethodPost, contactsPath, contactRequest("+919876543240"), http.StatusCreated, &created)
	contact := contactsPath + "/" + created.ID
	s.call(t, op, http.MethodPost, contact+"/verify", ports.VerifyUnverifiedContactRequest{Tier: "standard", ConsentGiven: true}, http.StatusOK, nil)
	leadID := s.publishedLead(t, op, created.ID)
	if !s.listed(t, buyer.token, leadID) {
		t.Fatalf("lead %s is not in the marketplace before the mark", leadID)
	}

	s.call(t, op, http.MethodPost, contact+"/do-not-contact", ports.DoNotContactRequest{Reason: "asked us to stop"}, http.StatusOK, nil)
	waitFor(t, "the lead to leave the marketplace", func() bool { return !s.listed(t, buyer.token, leadID) })
}

func contactRequest(mobile string) ports.CreateUnverifiedContactRequest {
	return ports.CreateUnverifiedContactRequest{
		ContactName: "Component Pharmacy", MobileE164: mobile, Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		BusinessType: "PCD", MedicineSystem: "Allopathic", OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	}
}

// stack is the module served over HTTP with its subscribers running.
type stack struct {
	url    string
	tokens tokens
}

// newStack serves the module; with chargeGate, no purchase is charged until it is closed.
func newStack(t *testing.T, chargeGate <-chan struct{}) *stack {
	t.Helper()
	pool := sharedPG.Pool(t)
	tx := pg.NewTransactor(pool)
	log := slog.New(slog.DiscardHandler)
	s := &stack{tokens: tokens{}}

	application := service.NewApplication(pool, tx, time.Now, service.Neighbours{Tree: fakeTree{}, Companies: fakeCompanies{}})
	mux := http.NewServeMux()
	ports.AddRoutes(mux, log, application, s.tokens, freshStamps{})
	ports.AddUploadRoutes(mux, log, application, noBudget{}, s.tokens, freshStamps{})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	s.url = server.URL

	_, handlers := service.NewEventHandlers(pool, tx)
	for i, h := range handlers {
		if chargeGate != nil && h.HandlerName() == subscribers.HandlerChargeAccountOnPurchaseRequested {
			handlers[i] = gated{EventHandler: h, open: chargeGate}
		}
	}
	runEvents(t, pool, log, handlers)
	return s
}

// sign registers a token for c.
func (s *stack) sign(c tokenclaims.Claims) string {
	token := "token-" + c.MembershipID
	c.RegisteredClaims = jwtv5.RegisteredClaims{Subject: uuid.NewString()}
	c.SecurityStamp, c.FamilyID = "stamp", uuid.NewString()
	s.tokens[token] = c
	return token
}

// operator signs in a member of the platform company who holds every platform permission.
func (s *stack) operator() string {
	p := permission.IdentityPermissions
	return s.sign(tokenclaims.Claims{
		TenantID: uuid.NewString(), TenantSlug: authn.PlatformTenantSlug, IsPlatform: true, MembershipID: uuid.NewString(),
		Permissions: []string{
			p.PlatformUnverifiedContacts.Manage, p.Marketplace.Leads.Browse, p.PlatformLeadEntitlements.Manage, p.PlatformMarketplaceCatalogue.Manage,
		},
	})
}

type member struct{ tenant, token string }

func (s *stack) buyer(tenant string) member {
	p := permission.IdentityPermissions.Marketplace
	return member{tenant: tenant, token: s.sign(tokenclaims.Claims{
		TenantID: tenant, MembershipID: uuid.NewString(), Permissions: []string{p.Leads.Browse, p.Leads.Purchase, p.Wallet.Read},
	})}
}

// entitle gives a company n free purchases, as a staff member does.
func (s *stack) entitle(t *testing.T, op, tenant string, n int) {
	t.Helper()
	s.call(t, op, http.MethodPut, "/api/v1/platform/lead-entitlements/"+tenant,
		ports.SetEntitlementRequest{Mode: "complimentary", AllowanceTotal: &n, Reason: "launch offer"}, http.StatusOK, nil)
}

// publishedLead waits for the lead a verified contact's event publishes.
func (s *stack) publishedLead(t *testing.T, op, contactID string) (leadID string) {
	t.Helper()
	waitFor(t, "the contact's lead", func() bool {
		var c ports.ContactDetailDto
		s.call(t, op, http.MethodGet, contactsPath+"/"+contactID, nil, http.StatusOK, &c)
		if c.PlatformLeadID == nil {
			return false
		}
		leadID = *c.PlatformLeadID
		res, err := s.send(t, op, http.MethodGet, "/api/v1/platform/catalogue/leads/"+leadID, nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode == http.StatusOK
	})
	return leadID
}

// request asks to buy a lead: the answer is a pending purchase.
func (s *stack) request(t *testing.T, token, leadID string) (p ports.PurchaseDto) {
	t.Helper()
	s.call(t, token, http.MethodPost, "/api/v1/marketplace/purchases", ports.RequestPurchaseBody{LeadID: leadID}, http.StatusCreated, &p)
	return p
}

// settled waits for the saga to take the purchase out of pending.
func (s *stack) settled(t *testing.T, token string, p ports.PurchaseDto) ports.PurchaseDto {
	t.Helper()
	waitFor(t, "the purchase to settle", func() bool {
		s.call(t, token, http.MethodGet, "/api/v1/marketplace/purchases/"+p.ID, nil, http.StatusOK, &p)
		return p.State != "pending"
	})
	return p
}

func (s *stack) listed(t *testing.T, token, leadID string) bool {
	t.Helper()
	var page ports.BrowseMarketplaceResponse
	s.call(t, token, http.MethodGet, "/api/v1/marketplace/leads", nil, http.StatusOK, &page)
	for _, l := range page.Items {
		if l.ID == leadID {
			return true
		}
	}
	return false
}

func (s *stack) send(t *testing.T, token, method, path string, body []byte) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, s.url+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Command-Id", uuid.NewString())
	return http.DefaultClient.Do(req)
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
		Retry:            messaging.RetryConfig{MaxRetries: 1, InitialInterval: 10 * time.Millisecond, MaxInterval: 50 * time.Millisecond, Multiplier: 2},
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

// call sends one request, requires the status and decodes the answer into out (when not nil).
func (s *stack) call(t *testing.T, token, method, path string, body any, status int, out any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.send(t, token, method, path, raw)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	answer, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != status {
		t.Fatalf("%s %s: %d %s, want %d", method, path, res.StatusCode, answer, status)
	}
	if out != nil {
		if err := json.Unmarshal(answer, out); err != nil {
			t.Fatalf("%s %s: %v %s", method, path, err, answer)
		}
	}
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

// gated holds a handler back until open is closed.
type gated struct {
	cqrs.EventHandler
	open <-chan struct{}
}

func (g gated) Handle(ctx context.Context, event any) error {
	select {
	case <-g.open:
	case <-ctx.Done():
		return ctx.Err()
	}
	return g.EventHandler.Handle(ctx, event)
}

// ----- the neighbours, faked -----

// fakeTree is a company where nobody reports to anybody.
type fakeTree struct{}

func (fakeTree) Subtree(_ context.Context, _ tenancy.ID, root string) ([]hierarchy.Node, error) {
	return []hierarchy.Node{{ID: root}}, nil
}

func (fakeTree) IsCurrentMember(context.Context, tenancy.ID, string) (bool, error) { return true, nil }

type fakeCompanies struct{}

func (fakeCompanies) Company(_ context.Context, id leadaccount.TenantID) (command.CompanyRef, error) {
	return command.CompanyRef{Name: "Buyer Pharma", Slug: "buyer-" + string(id)}, nil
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

type noBudget struct{}

func (noBudget) Allow(string) (bool, time.Duration) { return true, 0 }
