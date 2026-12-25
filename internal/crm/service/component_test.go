//go:build integration

// The module's component tests (ADR 0062): the application crm/service builds, its real routes and event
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
	"slices"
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
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	crmservice "github.com/leadkart/leadkart-go/internal/crm/service"
	platformevents "github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	// The host's registry seals the list specs before it serves (ADR 0089).
	for _, s := range crmports.ListSpecs() {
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

func TestComponent_LeadIsWorkedByTheTeam(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	manager, rep := s.team.member(""), ""
	rep = s.team.member(manager)
	p := permission.IdentityPermissions.Crm.Leads
	repTok := s.token(rep, p.Read, p.Manage)
	managerTok := s.token(manager, p.Read, p.Manage, p.Assign, p.ReadTeam)

	var created crmports.CreateLeadResponse
	s.call(t, repTok, http.MethodPost, "/api/v1/crm/leads", crmports.CreateLeadRequest{
		ContactName: "Mahesh Agarwal", PhoneE164: "+919876543210", City: "Indore", Pincode: "452001", BusinessType: "PCD",
	}, http.StatusCreated, &created)
	lead := "/api/v1/crm/leads/" + created.ID
	s.call(t, managerTok, http.MethodPost, lead+"/assign",
		crmports.AssignLeadRequest{AssigneeMembershipID: manager, Reason: "big account"}, http.StatusOK, nil)
	var got crmports.LeadDto
	s.call(t, managerTok, http.MethodGet, lead, nil, http.StatusOK, &got)
	if got.Source != "manual" || got.AssigneeMembershipID != manager {
		t.Fatalf("lead: source=%q assignee=%q, want manual and the manager", got.Source, got.AssigneeMembershipID)
	}

	s.call(t, managerTok, http.MethodPost, lead+"/notes", crmports.AddLeadNoteRequest{Body: "Wants a PCD price list"}, http.StatusCreated, nil)
	var reminder crmports.CreateReminderResponse
	s.call(t, managerTok, http.MethodPost, lead+"/reminders",
		crmports.CreateReminderRequest{AssignedToMembershipID: manager, DueAt: time.Now().Add(48 * time.Hour)}, http.StatusCreated, &reminder)
	later := time.Now().Add(96 * time.Hour).UTC().Truncate(time.Second)
	s.call(t, managerTok, http.MethodPost, "/api/v1/crm/reminders/"+reminder.ReminderID+"/reschedule",
		crmports.RescheduleReminderRequest{DueAt: later}, http.StatusOK, nil)

	due := s.reminders(t, managerTok)
	if len(due) != 1 || due[0].LeadID != created.ID || !due[0].DueAt.Equal(later) {
		t.Fatalf("follow-ups = %+v, want the one on the lead, due %s", due, later)
	}
}

func TestComponent_PurchasedLeadIsRoutedAndGetsAFirstCall(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	admin := s.team.member("")
	rep := s.team.member(admin)
	p := permission.IdentityPermissions.Crm
	tok := s.token(admin, p.Leads.Read, p.Leads.ReadAll, p.DistributionRules.Manage)
	hours := 2
	s.call(t, tok, http.MethodPut, "/api/v1/crm/distribution-rules", crmports.SetDistributionRulesRequest{
		Rules:          []crmports.DistributionRuleDto{{Kind: "round_robin", Members: []string{rep}, PincodePrefixes: []string{}, Districts: []string{}, States: []string{}}},
		FirstCallHours: &hours, Reason: "the rep takes everything",
	}, http.StatusOK, nil)

	s.publishPurchase(t, platformevents.LeadPurchasedV1{
		PurchaseID: uuid.NewString(), TenantIDClaim: s.tenant, PlatformLeadID: uuid.NewString(),
		PurchasedAt: time.Now().UTC(), PurchasedByMembershipID: admin,
		LeadSnapshot: platformevents.LeadSnapshot{ContactName: "Asha Pharma", MobileE164: "+919829011111", PinCode: "302001", City: "Jaipur"},
	})

	waitFor(t, "the first-call reminder", func() bool {
		return slices.ContainsFunc(s.reminders(t, tok), func(r crmports.ReminderDto) bool {
			return r.Type == "first_call" && r.AssignedToMembershipID == rep
		})
	})
	leads := s.leads(t, tok)
	if len(leads) != 1 || leads[0].AssigneeMembershipID != rep {
		t.Fatalf("leads = %+v, want the bought one with the rep", leads)
	}
}

func TestComponent_ImportedLeadsBringTheirNotesAndFollowUps(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	admin := s.team.member("")
	p := permission.IdentityPermissions.Crm.Leads
	tok := s.token(admin, p.Read, p.ReadAll, p.Manage, p.Import)

	var answer struct {
		Results []bulkimport.Landed `json:"results"`
	}
	s.call(t, tok, http.MethodPost, "/api/v1/crm/leads/bulk", bulkimport.LandingRequest[crmcommand.ImportLeadRow]{
		ImportID: uuid.New(), FileName: "leads.xlsx", LastChunk: true,
		Rows: []crmcommand.ImportLeadRow{{Key: "L1", Name: "Asha Pharma", Phone: "9829011111", Pincode: "302001",
			State: "Rajasthan", Stage: "Interested", Notes: "met at the Jaipur fair", NextFollowUp: "2099-01-05"}},
	}, http.StatusOK, &answer)
	if len(answer.Results) != 1 || answer.Results[0].ID == "" {
		t.Fatalf("import results = %+v", answer.Results)
	}
	id := answer.Results[0].ID

	waitFor(t, "the lead's note and follow-up", func() bool {
		var notes struct {
			Items []crmports.LeadNoteDto `json:"items"`
		}
		s.call(t, tok, http.MethodGet, "/api/v1/crm/leads/"+id+"/notes", nil, http.StatusOK, &notes)
		return len(notes.Items) == 1 && slices.ContainsFunc(s.reminders(t, tok), func(r crmports.ReminderDto) bool { return r.LeadID == id })
	})
}

// stack is the module served over HTTP with its subscribers running.
type stack struct {
	url    string
	pool   *pgxpool.Pool
	tx     *pg.Transactor
	tenant uuid.UUID
	team   *fakeTeam
	tokens tokens
}

func newStack(t *testing.T) *stack {
	t.Helper()
	pool := sharedPG.Pool(t)
	tx := pg.NewTransactor(pool)
	log := slog.New(slog.DiscardHandler)
	s := &stack{pool: pool, tx: tx, tenant: uuid.Must(uuid.NewV7()), team: &fakeTeam{managers: map[string]string{}}, tokens: tokens{}}
	neighbours := crmservice.Neighbours{Team: s.team, Owners: fakeOwners{}, HeldRows: fakeHeldRows{}, BusinessDay: fakeBusinessDay{}, History: fakeHistory{}, Members: fakeMembers{}}

	application := crmservice.NewApplication(pool, tx, time.Now, neighbours)
	mux := http.NewServeMux()
	crmports.AddRoutes(mux, log, application, s.tokens, freshStamps{}, tablehttp.NewExporter(log, time.Now), nil)
	crmports.AddBulkRoutes(mux, log, application, noBudget{}, s.tokens, freshStamps{})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	s.url = server.URL

	runEvents(t, pool, log, crmservice.NewEventHandlers(pool, tx, time.Now, neighbours, nil, log))
	return s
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

// publishPurchase writes the platform's purchase event to the outbox, as the platform module does.
func (s *stack) publishPurchase(t *testing.T, ev platformevents.LeadPurchasedV1) {
	t.Helper()
	err := s.tx.WithinTxPgxTenant(t.Context(), tenancy.ID(s.tenant.String()), func(ctx context.Context, tx pgx.Tx) error {
		return messaging.PublishOutbox(ctx, tx, platformevents.Topic, s.tenant, []platformevents.LeadPurchasedV1{ev})
	})
	if err != nil {
		t.Fatalf("publish the purchase: %v", err)
	}
}

// token signs a member of the stack's company in with perms. The top of the tree is the owner (rank 0),
// which the admin-tier permissions (the imports) require.
func (s *stack) token(membershipID string, perms ...string) string {
	token := "token-" + membershipID
	var rank *int
	if s.team.managers[membershipID] == "" {
		rank = new(int)
	}
	s.tokens[token] = tokenclaims.Claims{
		RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()},
		TenantID:         s.tenant.String(), MembershipID: membershipID, SecurityStamp: "stamp", FamilyID: uuid.NewString(), Permissions: perms, Rank: rank,
	}
	return token
}

// call sends one request, requires the status and decodes the answer into out (when not nil).
func (s *stack) call(t *testing.T, token, method, path string, body any, status int, out any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, s.url+path, bytes.NewReader(raw))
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
	if res.StatusCode != status {
		t.Fatalf("%s %s: %d %s, want %d", method, path, res.StatusCode, answer, status)
	}
	if out != nil {
		if err := json.Unmarshal(answer, out); err != nil {
			t.Fatalf("%s %s: %v %s", method, path, err, answer)
		}
	}
}

func (s *stack) reminders(t *testing.T, token string) []crmports.ReminderDto {
	t.Helper()
	var page struct {
		Items []crmports.ReminderDto `json:"items"`
	}
	s.call(t, token, http.MethodGet, "/api/v1/crm/reminders", nil, http.StatusOK, &page)
	return page.Items
}

func (s *stack) leads(t *testing.T, token string) []crmports.LeadDto {
	t.Helper()
	var page struct {
		Items []crmports.LeadDto `json:"items"`
	}
	s.call(t, token, http.MethodGet, "/api/v1/crm/leads", nil, http.StatusOK, &page)
	return page.Items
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

// fakeTeam is the company's reporting tree: member -> manager. It is filled before the first request.
type fakeTeam struct{ managers map[string]string }

func (f *fakeTeam) member(manager string) string {
	id := uuid.NewString()
	f.managers[id] = manager
	return id
}

func (f *fakeTeam) Subtree(_ context.Context, _ tenancy.ID, root string) ([]hierarchy.Node, error) {
	nodes := []hierarchy.Node{{ID: root}}
	for i := 0; i < len(nodes); i++ {
		for id, manager := range f.managers {
			if manager == nodes[i].ID {
				nodes = append(nodes, hierarchy.Node{ID: id, Depth: nodes[i].Depth + 1})
			}
		}
	}
	return nodes, nil
}

func (f *fakeTeam) LeftMemberIDs(context.Context, tenancy.ID) ([]string, error) { return nil, nil }

func (f *fakeTeam) EffectiveManager(_ context.Context, _ tenancy.ID, id string) (string, error) {
	return f.managers[id], nil
}

func (f *fakeTeam) IsCurrentMember(_ context.Context, _ tenancy.ID, id string) (bool, error) {
	_, ok := f.managers[id]
	return ok, nil
}

type fakeOwners struct{}

func (fakeOwners) MembersByOwnerKeys(context.Context, tenancy.ID, crmlead.OwnerKeySet) (crmcommand.OwnerMatches, error) {
	return crmcommand.OwnerMatches{}, nil
}

func (fakeOwners) OwnerKeysOf(context.Context, tenancy.ID, []string) (map[string]crmlead.OwnerKeys, error) {
	return map[string]crmlead.OwnerKeys{}, nil
}

func (fakeOwners) CurrentMembershipsOf(context.Context, string) (map[tenancy.ID][]string, error) {
	return map[tenancy.ID][]string{}, nil
}

type fakeHeldRows struct{}

func (fakeHeldRows) HeldRow(context.Context, tenancy.ID, uuid.UUID) (bulkimport.HeldRowView, error) {
	return bulkimport.HeldRowView{}, bulkimport.ErrHeldRowNotFound
}

type fakeBusinessDay struct{}

func (fakeBusinessDay) OffsetMinutes(context.Context, tenancy.ID) (int, error) { return 330, nil }

type fakeHistory struct{}

func (fakeHistory) ForLead(context.Context, tenancy.ID, []crmlead.ID, pagination.Cursor, int) (pagination.Page[query.LeadHistoryEvent], error) {
	return pagination.Page[query.LeadHistoryEvent]{}, nil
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

type fakeMembers struct{}

func (fakeMembers) MemberNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return map[string]string{}, nil
}
