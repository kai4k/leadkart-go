//go:build integration

// arch-test:no-timeout-needed — startWiredPostgresForHTTP bounds the container start; each request uses t.Context().
// arch-test:no-synctest — the proofs run the real outbox forwarder, router and adapters against a real
// Postgres; the saga's hops are asynchronous by design and the tests wait on the resource they read.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	notificationsadapters "github.com/leadkart/leadkart-go/internal/notifications/adapters"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	notificationssubscribers "github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	platformadapters "github.com/leadkart/leadkart-go/internal/platform/adapters"
	platformcommand "github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
	platformsubscribers "github.com/leadkart/leadkart-go/internal/platform/ports/subscribers"
)

var leadPurchaseStacks sync.Map // *pgxpool.Pool -> policyStack: the pool's pubsub and its one forwarder

// leadMobileSeq gives every seeded lead its own mobile number.
var leadMobileSeq atomic.Int64

// startLeadPurchaseStack runs the production outbox forwarder and a router with the three steps of the lead purchase
// saga, as cmd/worker wires them.
func startLeadPurchaseStack(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	startLeadPurchaseSteps(t, pool)
}

// leadPurchaseStack answers the pool's pubsub, starting its one outbox forwarder on first use.
func leadPurchaseStack(t *testing.T, pool *pgxpool.Pool) policyStack {
	t.Helper()
	log := silentLogger()
	if v, loaded := leadPurchaseStacks.Load(pool); loaded {
		s, _ := v.(policyStack)
		return s
	}
	s := policyStack{pool: pool, pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log)), tx: pg.NewTransactor(pool)}
	t.Cleanup(func() { _ = s.pubsub.Close() })
	leadPurchaseStacks.Store(pool, s)
	forwarder, err := messaging.NewOutboxForwarder(pool, s.pubsub, watermill.NewSlogLogger(log))
	if err != nil {
		t.Fatalf("messaging.NewOutboxForwarder: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := forwarder.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Logf("forwarder: %v", err)
		}
	}()
	t.Cleanup(func() { cancel(); <-done; _ = forwarder.Close() })
	return s
}

// startLeadPurchaseSteps runs the pool's outbox forwarder (once) and a router with the named saga steps (every step when
// none is named). An event whose step is not running is lost, as a lost answer is in production (the pubsub keeps nothing
// for a handler that is not subscribed); starting the step later and sending the request again must heal it.
func startLeadPurchaseSteps(t *testing.T, pool *pgxpool.Pool, steps ...string) {
	t.Helper()
	s := leadPurchaseStack(t, pool)
	tx := s.tx

	accounts := platformadapters.NewLeadAccountRepository(pool, tx)
	leads := e2eLeadRepository(pool, tx)
	outbox := platformadapters.NewOutboxEnqueuer()
	saga := platformsubscribers.NewPurchaseSagaSubscriber(
		platformcommand.NewChargeAccountHandler(tx, accounts, outbox, time.Now),
		platformcommand.NewConfirmPurchaseHandler(tx, leads, outbox, time.Now),
		platformcommand.NewFailPurchaseHandler(leads, time.Now))
	crmLeads := crmadapters.NewCrmLeadRepository(pool, tx)
	ingest := crmsubscribers.NewPurchasedLeadIngestor(crmcommand.NewIngestPurchasedLeadHandler(crmLeads, crmLeads, crmadapters.NewAssignmentHistoryRepository(pool, tx), tx, newProductionHierarchyReader(tx), time.Now,
		func() crmlead.ID { return crmlead.ID(ids.NewV7().String()) }, func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) }))
	linkPurchase := platformcommand.NewLinkPurchaseToCrmHandler(leads, leads)
	projectPhones := platformcommand.NewProjectLeadPhonesHandler(platformadapters.NewTenantLeadPhones(pool, tx, e2ePhoneKeyer), time.Now)
	createNotice := notificationscommand.NewCreateNotificationHandler(notificationsadapters.NewNotificationRepository(pool, tx), time.Now,
		func() notification.ID { return notification.ID(ids.NewV7().String()) })
	var handlers []cqrs.EventHandler
	all := slices.Concat(platformsubscribers.Handlers(nil, nil, saga, platformsubscribers.NewUnlistLeadOnDoNotContact(platformcommand.NewFollowDoNotContactHandler(leads, leads, time.Now))), crmsubscribers.Handlers(ingest, nil, nil),
		platformsubscribers.CrmPhoneHandlers(platformsubscribers.NewProjectCrmLeadPhones(projectPhones), platformsubscribers.NewProjectCrmLeadPhoneChange(projectPhones)),
		platformsubscribers.CrmPurchaseLinkHandlers(platformsubscribers.NewLinkPurchaseOnCrmLeadRegistered(linkPurchase), platformsubscribers.NewLinkPurchaseOnCrmPurchaseAttached(linkPurchase)),
		notificationssubscribers.Handlers(notificationssubscribers.NewLeadAssignedSubscriber(createNotice, silentLogger()), nil, nil, nil, nil, nil, nil, nil, nil))
	for _, h := range all {
		if len(steps) == 0 || slices.Contains(steps, h.HandlerName()) {
			handlers = append(handlers, h)
		}
	}
	s.runRouter(t, handlers)
}

// verifiedLead has staff create and verify a contact, and returns the new lead's id.
func (f platformE2E) verifiedLead(t *testing.T, opToken, name string) string {
	t.Helper()
	return f.verifiedLeadOf(t, opToken, platformports.CreateUnverifiedContactRequest{
		ContactName: name, MobileE164: fmt.Sprintf("+9198765%05d", leadMobileSeq.Add(1)), Email: "saga@pharmacy.test", Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		HasDrugLicence: true, BusinessType: "PCD", MedicineSystem: "Allopathic", ProductRanges: []string{"Antibiotics"}, DosageForms: []string{"Tablet"}, OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	})
}

// verifiedLeadOf has staff create the contact the request describes, log a call and verify it, and returns the new lead's id.
func (f platformE2E) verifiedLeadOf(t *testing.T, opToken string, req platformports.CreateUnverifiedContactRequest) string {
	t.Helper()
	r := f.id.authedJSON(t, http.MethodPost, "/api/v1/platform/unverified-contacts", opToken, req)
	var created platformports.CreateUnverifiedContactResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &created) != nil {
		t.Fatalf("create contact: %d %s", r.status, r.body)
	}
	if c := f.id.authedJSON(t, http.MethodPost, "/api/v1/platform/unverified-contacts/"+created.ID+"/calls", opToken, platformports.LogVerificationCallRequest{Outcome: "no_answer", Notes: "rang out"}); c.status != http.StatusCreated {
		t.Fatalf("log call: %d %s", c.status, c.body)
	}
	f.startPublishStep(t)
	return f.verifyAndAwaitLead(t, opToken, created.ID)
}

// buyerWithAllowance registers a company with a buyer token and a free allowance of n purchases.
func (f platformE2E) buyerWithAllowance(t *testing.T, slug string, n int) registeredTenant {
	t.Helper()
	b := f.id.registerAndLogin(t, slug)
	b.AccessToken = f.mintBuyerToken(t, b)
	f.seedAllowance(t, b.TenantID, n)
	return b
}

func (f platformE2E) requestPurchase(t *testing.T, b registeredTenant, leadID string) httpResp {
	t.Helper()
	return f.id.authedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, platformports.RequestPurchaseBody{LeadID: leadID})
}

func (f platformE2E) purchase(t *testing.T, b registeredTenant, id string) (int, platformports.PurchaseDto) {
	t.Helper()
	r := f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/purchases/"+id, b.AccessToken, nil)
	var dto platformports.PurchaseDto
	_ = json.Unmarshal(r.body, &dto) // arch-test:ignore-err — a refusal body is not a dto; the status is asserted
	return r.status, dto
}

func (f platformE2E) waitPurchase(t *testing.T, b registeredTenant, id, want string) platformports.PurchaseDto {
	t.Helper()
	var dto platformports.PurchaseDto
	waitFor(t, "purchase "+id+" to be "+want, func() bool {
		var st int
		st, dto = f.purchase(t, b, id)
		return st == http.StatusOK && dto.State == want
	})
	return dto
}

func createdID(t *testing.T, r httpResp) string {
	t.Helper()
	var out struct {
		ID string `json:"id"`
	}
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &out) != nil || out.ID == "" {
		t.Fatalf("purchase request: %d %s", r.status, r.body)
	}
	return out.ID
}

func TestE2E_Marketplace_BuyFreeEndToEnd(t *testing.T) {
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	lead := f.verifiedLead(t, op, "Saga Pharmacy")
	b := f.buyerWithAllowance(t, "sagabuyer", 3)

	id := createdID(t, f.requestPurchase(t, b, lead))
	dto := f.waitPurchase(t, b, id, "confirmed")
	if dto.AmountPaisa == nil || *dto.AmountPaisa != 0 || dto.PricingMode == nil || *dto.PricingMode != "complimentary" || dto.Stalled {
		t.Errorf("purchase = %+v, want confirmed at 0 paisa in complimentary mode", dto)
	}
	w := f.id.authedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil)
	var wallet platformports.LeadWalletResponse
	if err := json.Unmarshal(w.body, &wallet); err != nil || wallet.AllowanceUsed != 1 {
		t.Errorf("wallet %s: allowance used %d, want 1 (%v)", w.body, wallet.AllowanceUsed, err)
	}
	// The CRM hop: the purchased lead lands in the buyer's CRM with its name and phone.
	crmLeads := crmadapters.NewCrmLeadRepository(f.Pool, pg.NewTransactor(f.Pool))
	waitFor(t, "the purchased lead in the buyer's CRM", func() bool {
		l, err := crmLeads.GetBySourcePurchaseID(t.Context(), tenant.ID(b.TenantID), id)
		return err == nil && l.Profile().ContactName == "Saga Pharmacy" && l.Profile().PhoneE164 != ""
	})
	if r := f.requestPurchase(t, b, lead); r.status != http.StatusConflict || decodeErrorCode(t, r.body) != platformports.ErrCodeAlreadyOwned {
		t.Errorf("buying it again: %d %s, want 409 already_owned", r.status, r.body)
	}
}

func TestE2E_Marketplace_ExhaustedAllowanceRefusesTheNextPurchase(t *testing.T) {
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	lead := f.verifiedLead(t, op, "Decline Pharmacy")
	b := f.buyerWithAllowance(t, "declinebuyer", 1)
	other := f.buyerWithAllowance(t, "declineother", 5)

	first := createdID(t, f.requestPurchase(t, b, lead))
	f.waitPurchase(t, b, first, "confirmed")
	// the allowance is used up: the precheck refuses before a slot is taken
	if r := f.requestPurchase(t, b, lead); r.status != http.StatusConflict {
		t.Fatalf("second purchase by the same company: %d %s", r.status, r.body)
	}
	// another company's purchase is unaffected
	id := createdID(t, f.requestPurchase(t, other, lead))
	f.waitPurchase(t, other, id, "confirmed")
}

func TestE2E_Marketplace_EarlyRefusalWritesNothing(t *testing.T) {
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	lead := f.verifiedLead(t, op, "Refusal Pharmacy")
	exhausted := f.buyerWithAllowance(t, "refbuyer", 1)
	first := createdID(t, f.requestPurchase(t, exhausted, lead))
	f.waitPurchase(t, exhausted, first, "confirmed")
	lead2 := f.verifiedLead(t, op, "Second Pharmacy")

	r := f.requestPurchase(t, exhausted, lead2)
	if r.status != http.StatusConflict || decodeErrorCode(t, r.body) != "allowance_exhausted" {
		t.Fatalf("exhausted allowance: %d %s, want 409 allowance_exhausted", r.status, r.body)
	}
	// nothing was written: the second lead still has its whole sale limit, another company buys it
	other := f.buyerWithAllowance(t, "refother", 1)
	id := createdID(t, f.requestPurchase(t, other, lead2))
	f.waitPurchase(t, other, id, "confirmed")
}

func TestE2E_Marketplace_PaidModeUnavailable(t *testing.T) {
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	lead := f.verifiedLead(t, op, "Paid Pharmacy")
	b := f.id.registerAndLogin(t, "paidbuyer")
	b.AccessToken = f.mintBuyerToken(t, b)
	f.openAccount(t, b) // a paid, empty account: paid mode is off until the gateway exists
	r := f.requestPurchase(t, b, lead)
	if r.status != http.StatusConflict || decodeErrorCode(t, r.body) != "paid_mode_unavailable" {
		t.Fatalf("paid account: %d %s, want 409 paid_mode_unavailable", r.status, r.body)
	}
}

func TestE2E_Marketplace_UnlistedIs404SoldOutIs409(t *testing.T) {
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	tx := pg.NewTransactor(f.Pool)
	leads := e2eLeadRepository(f.Pool, tx)
	now := time.Now().UTC() // arch-test:wall-clock — integration fixture; no assertion pins it

	unlisted := f.verifiedLead(t, op, "Unlisted Pharmacy")
	if err := leads.UpdateByID(t.Context(), platformlead.ID(unlisted), func(l *platformlead.PlatformLead) (bool, error) {
		return true, l.Unlist("duplicate", now)
	}); err != nil {
		t.Fatal(err)
	}
	b := f.buyerWithAllowance(t, "unlbuyer", 5)
	if r := f.requestPurchase(t, b, unlisted); r.status != http.StatusNotFound || decodeErrorCode(t, r.body) != platformports.ErrCodeLeadNotFound {
		t.Errorf("unlisted lead: %d %s, want 404 lead_not_found", r.status, r.body)
	}

	soldOut := f.verifiedLead(t, op, "Sold Out Pharmacy")
	if err := leads.UpdateByID(t.Context(), platformlead.ID(soldOut), func(l *platformlead.PlatformLead) (bool, error) {
		return true, l.ChangeTier(platformlead.TierPremium, 1, 200000, now)
	}); err != nil {
		t.Fatal(err)
	}
	first := f.buyerWithAllowance(t, "sobuyer1", 5)
	id := createdID(t, f.requestPurchase(t, first, soldOut))
	f.waitPurchase(t, first, id, "confirmed")
	second := f.buyerWithAllowance(t, "sobuyer2", 5)
	if r := f.requestPurchase(t, second, soldOut); r.status != http.StatusConflict || decodeErrorCode(t, r.body) != platformports.ErrCodeLeadSoldOut {
		t.Errorf("sold out lead: %d %s, want 409 lead_sold_out", r.status, r.body)
	}
}

func TestE2E_Marketplace_GetPurchaseOnlyTheBuyerWithoutRead(t *testing.T) {
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	lead := f.verifiedLead(t, op, "Read Pharmacy")
	b := f.buyerWithAllowance(t, "readbuyer", 2)
	id := createdID(t, f.requestPurchase(t, b, lead))
	f.waitPurchase(t, b, id, "confirmed")

	stranger := f.buyerWithAllowance(t, "readstranger", 1)
	if st, _ := f.purchase(t, stranger, id); st != http.StatusNotFound {
		t.Errorf("another company reading the purchase: %d, want 404", st)
	}
	// a colleague holding only the purchase permission reads their own purchases only
	colleague := b
	colleague.MembershipID = ids.NewV7().String()
	colleague.AccessToken = f.mintBuyerTokenWith(t, colleague, permission.IdentityPermissions.Marketplace.Leads.Purchase)
	if st, _ := f.purchase(t, colleague, id); st != http.StatusNotFound {
		t.Errorf("a purchaser reading a colleague's purchase: %d, want 404", st)
	}
}

func TestE2E_Marketplace_PurchaseReplayWritesOnce(t *testing.T) {
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	lead := f.verifiedLead(t, op, "Replay Pharmacy")
	b := f.buyerWithAllowance(t, "replaybuyer", 5)
	hdr := map[string]string{"X-Command-Id": "0192f7a0-0000-7000-8000-00000000c0de"}
	body := platformports.RequestPurchaseBody{LeadID: lead}
	first := f.id.doWithHeaders(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, body, hdr)
	second := f.id.doWithHeaders(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, body, hdr)
	if first.status != http.StatusCreated || second.status != http.StatusCreated {
		t.Fatalf("first %d %s, replay %d %s", first.status, first.body, second.status, second.body)
	}
	id := createdID(t, first)
	f.waitPurchase(t, b, id, "confirmed")
	w := f.id.authedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil)
	var wallet platformports.LeadWalletResponse
	if err := json.Unmarshal(w.body, &wallet); err != nil || wallet.AllowanceUsed != 1 {
		t.Errorf("wallet %s: allowance used %d, want 1 (a replayed command writes once)", w.body, wallet.AllowanceUsed)
	}
}

// "Try again" re-sends a pending purchase's request by its id (ADR 0086 section 5). Both requests reach the account,
// which answers the purchase once: one use of the allowance, one confirmed purchase.
func TestE2E_Marketplace_TryAgainChargesOnce(t *testing.T) {
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	lead := f.verifiedLead(t, op, "Retry Pharmacy")
	b := f.buyerWithAllowance(t, "retrybuyer", 3)
	id := createdID(t, f.requestPurchase(t, b, lead)) // no worker yet: the purchase stays pending
	path := "/api/v1/marketplace/purchases/" + id + "/retry"

	stranger := f.buyerWithAllowance(t, "retrystranger", 3)
	if r := f.id.authedJSON(t, http.MethodPost, path, stranger.AccessToken, nil); r.status != http.StatusNotFound {
		t.Fatalf("another company's try again: %d %s, want 404", r.status, r.body)
	}
	r := f.id.authedJSON(t, http.MethodPost, path, b.AccessToken, nil)
	var dto platformports.PurchaseDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &dto) != nil || dto.State != "pending" || dto.ID != id {
		t.Fatalf("try again: %d %s, want 200 with the pending purchase", r.status, r.body)
	}

	startLeadPurchaseStack(t, f.Pool)
	f.waitPurchase(t, b, id, "confirmed")
	w := f.id.authedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil)
	var wallet platformports.LeadWalletResponse
	if err := json.Unmarshal(w.body, &wallet); err != nil || wallet.AllowanceUsed != 1 {
		t.Errorf("wallet %s: allowance used %d, want 1 (the account answers a purchase once)", w.body, wallet.AllowanceUsed)
	}
	if r := f.id.authedJSON(t, http.MethodPost, path, b.AccessToken, nil); r.status != http.StatusOK {
		t.Errorf("try again on a confirmed purchase: %d %s, want 200 (the lead is published again)", r.status, r.body)
	}
}

func (f platformE2E) walletUsed(t *testing.T, b registeredTenant) int {
	t.Helper()
	w := f.id.authedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil)
	var wallet platformports.LeadWalletResponse
	if err := json.Unmarshal(w.body, &wallet); err != nil {
		t.Fatalf("wallet %s: %v", w.body, err)
	}
	return wallet.AllowanceUsed
}

func (f platformE2E) tryAgain(t *testing.T, b registeredTenant, id string) {
	t.Helper()
	if r := f.id.authedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases/"+id+"/retry", b.AccessToken, nil); r.status != http.StatusOK {
		t.Fatalf("try again: %d %s", r.status, r.body)
	}
}

const (
	stepCharge  = platformsubscribers.HandlerChargeAccountOnPurchaseRequested
	stepConfirm = platformsubscribers.HandlerConfirmPurchaseOnCharged
	stepFail    = platformsubscribers.HandlerFailPurchaseOnDeclined
)

// C1, loss 1: the request never reached the account. Try again sends it; the purchase confirms, charged once.
func TestE2E_Marketplace_LostRequestHealsByTryAgain(t *testing.T) {
	f := newPlatformE2E(t)
	startLeadPurchaseSteps(t, f.Pool, stepConfirm, stepFail) // nobody answers requests
	op := f.mintPlatformOperatorToken(t)
	lead := f.verifiedLead(t, op, "Lost Request Pharmacy")
	b := f.buyerWithAllowance(t, "lostreq", 3)
	id := createdID(t, f.requestPurchase(t, b, lead))
	if st, dto := f.purchase(t, b, id); st != http.StatusOK || dto.State != "pending" {
		t.Fatalf("purchase %d %+v, want pending", st, dto)
	}

	startLeadPurchaseSteps(t, f.Pool, stepCharge) // the account is back
	f.tryAgain(t, b, id)
	f.waitPurchase(t, b, id, "confirmed")
	if used := f.walletUsed(t, b); used != 1 {
		t.Errorf("allowance used %d, want 1", used)
	}
}

// C1, loss 2: the account charged, but its answer never reached the lead. Try again makes the account repeat the recorded
// answer: the lead confirms, and the company is charged once.
func TestE2E_Marketplace_LostChargeAnswerHealsByTryAgain(t *testing.T) {
	f := newPlatformE2E(t)
	startLeadPurchaseSteps(t, f.Pool, stepCharge, stepFail) // nobody applies a charge
	op := f.mintPlatformOperatorToken(t)
	lead := f.verifiedLead(t, op, "Lost Charge Pharmacy")
	b := f.buyerWithAllowance(t, "lostchg", 3)
	id := createdID(t, f.requestPurchase(t, b, lead))
	waitFor(t, "the account to charge", func() bool { return f.walletUsed(t, b) == 1 })
	if st, dto := f.purchase(t, b, id); st != http.StatusOK || dto.State != "pending" {
		t.Fatalf("purchase %d %+v, want pending while the answer is lost", st, dto)
	}

	startLeadPurchaseSteps(t, f.Pool, stepConfirm)
	f.tryAgain(t, b, id)
	f.waitPurchase(t, b, id, "confirmed")
	if used := f.walletUsed(t, b); used != 1 {
		t.Errorf("allowance used %d, want 1: the repeat must not charge again", used)
	}
}

// C1, loss 3, and the decline end to end: two requests pass the precheck while the allowance covers one; the account
// charges the first and declines the second; the decline's answer is lost. Try again repeats it: the second purchase fails,
// the slot is released, and nothing more is charged, even after staff raise the allowance.
func TestE2E_Marketplace_LostDeclineAnswerHealsByTryAgain(t *testing.T) {
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	first := f.verifiedLead(t, op, "Decline One Pharmacy")
	second := f.verifiedLead(t, op, "Decline Two Pharmacy")
	b := f.id.registerAndLogin(t, "lostdec")
	b.AccessToken = f.mintBuyerToken(t, b)
	f.seedAllowance(t, b.TenantID, 1)
	// both requests are taken while the allowance is not yet used (the precheck passes), as two tabs would; the worker is
	// not running yet, so both wait in the outbox
	idA := createdID(t, f.requestPurchase(t, b, first))
	idB := createdID(t, f.requestPurchase(t, b, second))

	startLeadPurchaseSteps(t, f.Pool, stepCharge, stepConfirm) // nobody applies a decline
	var won, lost string
	waitFor(t, "one purchase to confirm", func() bool {
		for _, id := range []string{idA, idB} {
			if _, dto := f.purchase(t, b, id); dto.State == "confirmed" {
				won = id
			}
		}
		return won != ""
	})
	for _, id := range []string{idA, idB} {
		if id != won {
			lost = id
		}
	}
	waitFor(t, "the account to answer both", func() bool {
		_, errA := f.accounts.GetEntryByPurchase(t.Context(), leadaccount.TenantID(b.TenantID), idA)
		_, errB := f.accounts.GetEntryByPurchase(t.Context(), leadaccount.TenantID(b.TenantID), idB)
		return errA == nil && errB == nil
	})
	if st, dto := f.purchase(t, b, lost); st != http.StatusOK || dto.State != "pending" {
		t.Fatalf("declined purchase %d %+v, want pending while the decline is lost", st, dto)
	}

	startLeadPurchaseSteps(t, f.Pool, stepFail)
	f.tryAgain(t, b, lost)
	dto := f.waitPurchase(t, b, lost, "failed")
	if dto.FailureCode == nil || *dto.FailureCode != "allowance_exhausted" {
		t.Errorf("failure code %v, want allowance_exhausted", dto.FailureCode)
	}
	if used := f.walletUsed(t, b); used != 1 {
		t.Errorf("allowance used %d, want 1", used)
	}
	// a failed purchase is final: Try again refuses it
	if r := f.id.authedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases/"+lost+"/retry", b.AccessToken, nil); r.status != http.StatusConflict || decodeErrorCode(t, r.body) != platformports.ErrCodeNotPending {
		t.Errorf("try again on a failed purchase: %d %s, want 409 not_pending", r.status, r.body)
	}
}

// A charge whose answer cannot be queued rolls back with it: no ledger entry and no allowance used stay behind, so Try
// again charges it afresh (the ledger is unique on the purchase and would otherwise hide the lost answer).
func TestE2E_Marketplace_AnAnswerThatCannotBeQueuedLeavesNoEntry(t *testing.T) {
	f := newPlatformE2E(t)
	b := f.buyerWithAllowance(t, "rollbackbuyer", 3)
	tx := pg.NewTransactor(f.Pool)
	accounts := platformadapters.NewLeadAccountRepository(f.Pool, tx)
	h := platformcommand.NewChargeAccountHandler(tx, accounts, failingOutbox{}, time.Now)

	purchaseID := platformlead.PurchaseID(ids.NewV7().String())
	err := h.Handle(t.Context(), platformcommand.ChargeAccountCommand{
		PurchaseID: purchaseID, PlatformLeadID: platformlead.ID(ids.NewV7().String()),
		TenantID: platformlead.TenantID(b.TenantID), ListPricePaisa: 50000,
	})
	if err == nil {
		t.Fatal("charge with a failing outbox answered nil")
	}
	w := f.id.authedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil)
	var wallet platformports.LeadWalletResponse
	if json.Unmarshal(w.body, &wallet) != nil || wallet.AllowanceUsed != 0 {
		t.Errorf("wallet %s: allowance used %d, want 0 (the charge rolled back)", w.body, wallet.AllowanceUsed)
	}
	if _, err := accounts.GetEntryByPurchase(t.Context(), leadaccount.TenantID(b.TenantID), purchaseID.String()); !errors.Is(err, leadaccount.ErrEntryNotFound) {
		t.Errorf("ledger entry after the rollback: %v, want ErrEntryNotFound", err)
	}
}

type failingOutbox struct{}

func (failingOutbox) EnqueueInTx(context.Context, ...integrationevents.Event) error {
	return errors.New("outbox down")
}

// An operator scoped into a company by X-Tenant-Id reads that company's purchase, as it reads its wallet: the read uses
// the effective tenant, not the operator's own.
func TestE2E_Marketplace_AnOperatorScopedByHeaderReadsThePurchase(t *testing.T) {
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	lead := f.verifiedLead(t, op, "Scoped Pharmacy")
	b := f.buyerWithAllowance(t, "scopedbuyer", 3)
	id := createdID(t, f.requestPurchase(t, b, lead))
	f.waitPurchase(t, b, id, "confirmed")

	reader := mintOperatorJWTExact(t, f.id, "", []string{permission.IdentityPermissions.Marketplace.Purchases.Read, permission.IdentityPermissions.Platform.TenantsView}, true)
	r := f.id.doWithHeaders(t, http.MethodGet, "/api/v1/marketplace/purchases/"+id, reader, nil, map[string]string{"X-Tenant-Id": b.TenantID})
	var dto platformports.PurchaseDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &dto) != nil || dto.ID != id {
		t.Fatalf("scoped read: %d %s, want the company's purchase", r.status, r.body)
	}
}

// A Try again on a confirmed purchase publishes the lead to the buyer's CRM again while the CRM link is not recorded; the CRM
// ingests by purchase id, so the buyer still has one CRM lead for it, and the allowance is not spent again.
func TestE2E_Marketplace_TryAgainOnAConfirmedPurchaseLeavesOneCRMLead(t *testing.T) {
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	lead := f.verifiedLead(t, op, "Twice Pharmacy")
	b := f.buyerWithAllowance(t, "twicebuyer", 3)
	id := createdID(t, f.requestPurchase(t, b, lead))
	f.waitPurchase(t, b, id, "confirmed")
	crmLeads := crmadapters.NewCrmLeadRepository(f.Pool, pg.NewTransactor(f.Pool))
	waitFor(t, "the purchased lead in the buyer's CRM", func() bool {
		_, err := crmLeads.GetBySourcePurchaseID(t.Context(), tenant.ID(b.TenantID), id)
		return err == nil
	})

	f.tryAgain(t, b, id)
	f.tryAgain(t, b, id)
	waitFor(t, "the republished events are all handled", func() bool {
		return len(messagingtest.DrainOutbox(t.Context(), t, f.Pool)) == 0
	})

	// the CRM holds the one lead of the purchase (the table is unique on it), and no republished delivery was dead-lettered
	if _, err := crmLeads.GetBySourcePurchaseID(t.Context(), tenant.ID(b.TenantID), id); err != nil {
		t.Fatalf("the CRM lead of the purchase: %v", err)
	}
	if n := messagingtest.DeadLetterCount(t.Context(), t, f.Pool, crmsubscribers.HandlerIngestLeadPurchased); n != 0 {
		t.Errorf("%d dead letters of the CRM ingest, want none: a lead already there is a no-op", n)
	}
	if used := f.walletUsed(t, b); used != 1 {
		t.Errorf("allowance used = %d, want 1: Try again spends nothing", used)
	}
}

var publishSteps sync.Map // *pgxpool.Pool -> struct{}: the pool already runs the publish step

// startPublishStep runs, once per pool, the step that publishes a lead when its contact is verified, as cmd/worker wires it.
func (f platformE2E) startPublishStep(t *testing.T) {
	t.Helper()
	if _, loaded := publishSteps.LoadOrStore(f.Pool, struct{}{}); loaded {
		return
	}
	tx := pg.NewTransactor(f.Pool)
	contacts := platformadapters.NewUnverifiedContactRepository(f.Pool, tx)
	leads := e2eLeadRepository(f.Pool, tx)
	publish := platformsubscribers.NewPublishLeadOnContactVerified(platformcommand.NewPublishLeadHandler(tx, contacts, platformadapters.NewMobileRegistry(f.Pool), leads, platformadapters.NewOutboxEnqueuer(), time.Now))
	s := leadPurchaseStack(t, f.Pool)
	verifyUpload := platformsubscribers.NewVerifyUploadContacts(platformcommand.NewVerifyUploadContactsHandler(
		platformadapters.NewContactUploadReader(f.Pool, tx),
		platformcommand.NewVerifyUploadContactHandler(tx, contacts, platformadapters.NewLeadTierReader(f.Pool), platformadapters.NewOutboxEnqueuer(), time.Now, func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) }), 2))
	s.runRouter(t, platformsubscribers.SupplyHandlers(publish, verifyUpload))
}

// verifyAndAwaitLead has staff verify the contact (tier standard, consent given) and waits for the worker step to publish
// its lead; it answers the lead's id.
func (f platformE2E) verifyAndAwaitLead(t *testing.T, opToken, contactID string) string {
	t.Helper()
	path := "/api/v1/platform/unverified-contacts/" + contactID
	r := f.id.authedJSON(t, http.MethodPost, path+"/verify", opToken, platformports.VerifyUnverifiedContactRequest{Tier: "standard", ConsentGiven: true})
	if r.status != http.StatusOK {
		t.Fatalf("verify: %d %s", r.status, r.body)
	}
	return f.awaitLead(t, opToken, contactID)
}

// awaitLead waits for the worker step to publish the verified contact's lead and answers the lead's id.
func (f platformE2E) awaitLead(t *testing.T, opToken, contactID string) string {
	t.Helper()
	path := "/api/v1/platform/unverified-contacts/" + contactID
	deadline := time.Now().Add(20 * time.Second)
	for {
		var d platformports.ContactDetailDto
		g := f.id.authedJSON(t, http.MethodGet, path, opToken, nil)
		if g.status == http.StatusOK && json.Unmarshal(g.body, &d) == nil && !d.Publishing && d.PlatformLeadID != nil {
			return *d.PlatformLeadID
		}
		if time.Now().After(deadline) {
			t.Fatalf("the lead of contact %s was not published: %d %s", contactID, g.status, g.body)
		}
		time.Sleep(100 * time.Millisecond) // arch-test:wait-justified — polls the worker step that publishes the lead; nothing in the API signals it
	}
}

// e2ePhoneKeyer keys the leads' phone stand-ins the way production does (cmd/api and cmd/worker share one secret): the lead the
// worker publishes and the number the CRM projection records must meet in one key.
var e2ePhoneKeyer = platformadapters.NewPhoneKeyer([]byte("e2e-secret-for-the-lead-phone-keys!"))

// e2eLeadRepository is the marketplace lead repository as cmd/api wires it: with the phone keyer.
func e2eLeadRepository(pool *pgxpool.Pool, tx *pg.Transactor) *platformadapters.PlatformLeadRepository {
	return platformadapters.NewPlatformLeadRepository(pool, tx, platformadapters.WithPhoneKeyer(e2ePhoneKeyer))
}
