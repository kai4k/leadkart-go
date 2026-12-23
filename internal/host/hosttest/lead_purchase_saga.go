//go:build integration

package hosttest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/host"
	notificationsadapters "github.com/leadkart/leadkart-go/internal/notifications/adapters"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	notificationssubscribers "github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
	platformadapters "github.com/leadkart/leadkart-go/internal/platform/adapters"
	platformcommand "github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
	platformsubscribers "github.com/leadkart/leadkart-go/internal/platform/ports/subscribers"
)

var leadPurchaseStacks sync.Map

// leadMobileSeq gives every seeded lead its own mobile number.
var leadMobileSeq atomic.Int64

// startLeadPurchaseStack runs the production outbox forwarder and a router with the three steps of the lead purchase
// saga, as cmd/worker wires them.
func StartLeadPurchaseStack(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	StartLeadPurchaseSteps(t, pool)
}

// leadPurchaseStack answers the pool's pubsub, starting its one outbox forwarder on first use.
func leadPurchaseStack(t *testing.T, pool *pgxpool.Pool) PolicyStack {
	t.Helper()
	log := SilentLogger()
	if v, loaded := leadPurchaseStacks.Load(pool); loaded {
		s, _ := v.(PolicyStack)
		return s
	}
	s := PolicyStack{Pool: pool, Pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log)), Tx: pg.NewTransactor(pool)}
	t.Cleanup(func() { _ = s.Pubsub.Close() })
	leadPurchaseStacks.Store(pool, s)
	forwarder, err := messaging.NewOutboxForwarder(pool, s.Pubsub, watermill.NewSlogLogger(log))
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
func StartLeadPurchaseSteps(t *testing.T, pool *pgxpool.Pool, steps ...string) {
	t.Helper()
	s := leadPurchaseStack(t, pool)
	tx := s.Tx

	accounts := platformadapters.NewLeadAccountRepository(pool, tx)
	leads := platformadapters.NewPlatformLeadRepository(pool, tx)
	outbox := platformadapters.NewOutboxEnqueuer()
	saga := platformsubscribers.NewPurchaseSagaSubscriber(
		platformcommand.NewChargeAccountHandler(tx, accounts, outbox, time.Now),
		platformcommand.NewConfirmPurchaseHandler(tx, leads, outbox, time.Now),
		platformcommand.NewFailPurchaseHandler(leads, time.Now))
	crmLeads := crmadapters.NewCrmLeadRepository(pool, tx)
	ingest := crmsubscribers.NewPurchasedLeadIngestor(crmcommand.NewIngestPurchasedLeadHandler(crmLeads, crmLeads, crmadapters.NewAssignmentHistoryRepository(pool, tx), tx, host.NewProductionHierarchyReader(tx), time.Now,
		func() crmlead.ID { return crmlead.ID(ids.NewV7().String()) }, func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) }))
	linkPurchase := platformcommand.NewLinkPurchaseToCrmHandler(leads, leads)
	createNotice := notificationscommand.NewCreateNotificationHandler(notificationsadapters.NewNotificationRepository(pool, tx), time.Now,
		func() notification.ID { return notification.ID(ids.NewV7().String()) })
	var handlers []cqrs.EventHandler
	all := slices.Concat(platformsubscribers.Handlers(nil, nil, saga, platformsubscribers.NewUnlistLeadOnDoNotContact(platformcommand.NewFollowDoNotContactHandler(leads, leads, time.Now))), crmsubscribers.Handlers(ingest, nil, nil), newDistributionHandlers(pool),
		platformsubscribers.CrmPurchaseLinkHandlers(platformsubscribers.NewLinkPurchaseOnCrmLeadRegistered(linkPurchase), platformsubscribers.NewLinkPurchaseOnCrmPurchaseAttached(linkPurchase)),
		notificationssubscribers.Handlers(notificationssubscribers.NewLeadAssignedSubscriber(createNotice, SilentLogger()), nil, nil, nil, nil, nil, nil, nil, nil))
	for _, h := range all {
		if len(steps) == 0 || slices.Contains(steps, h.HandlerName()) {
			handlers = append(handlers, h)
		}
	}
	s.RunRouter(t, handlers)
}

// verifiedLead has staff create and verify a contact, and returns the new lead's id.
func (f PlatformHTTP) VerifiedLead(t *testing.T, opToken, name string) string {
	t.Helper()
	return f.VerifiedLeadOf(t, opToken, platformports.CreateUnverifiedContactRequest{
		ContactName: name, MobileE164: fmt.Sprintf("+9198765%05d", leadMobileSeq.Add(1)), Email: "saga@pharmacy.test", Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		HasDrugLicence: true, BusinessType: "PCD", MedicineSystem: "Allopathic", ProductRanges: []string{"Antibiotics"}, DosageForms: []string{"Tablet"}, OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	})
}

// verifiedLeadOf has staff create the contact the request describes, log a call and verify it, and returns the new lead's id.
func (f PlatformHTTP) VerifiedLeadOf(t *testing.T, opToken string, req platformports.CreateUnverifiedContactRequest) string {
	t.Helper()
	r := f.Id.AuthedJSON(t, http.MethodPost, "/api/v1/platform/unverified-contacts", opToken, req)
	var created platformports.CreateUnverifiedContactResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &created) != nil {
		t.Fatalf("create contact: %d %s", r.Status, r.Body)
	}
	if c := f.Id.AuthedJSON(t, http.MethodPost, "/api/v1/platform/unverified-contacts/"+created.ID+"/calls", opToken, platformports.LogVerificationCallRequest{Outcome: "no_answer", Notes: "rang out"}); c.Status != http.StatusCreated {
		t.Fatalf("log call: %d %s", c.Status, c.Body)
	}
	f.StartPublishStep(t)
	return f.VerifyAndAwaitLead(t, opToken, created.ID)
}

// buyerWithAllowance registers a company with a buyer token and a free allowance of n purchases.
func (f PlatformHTTP) BuyerWithAllowance(t *testing.T, slug string, n int) RegisteredTenant {
	t.Helper()
	b := f.Id.RegisterAndLogin(t, slug)
	b.AccessToken = f.MintBuyerToken(t, b)
	f.SeedAllowance(t, b.TenantID, n)
	return b
}

func (f PlatformHTTP) RequestPurchase(t *testing.T, b RegisteredTenant, leadID string) HttpResp {
	t.Helper()
	return f.Id.AuthedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, platformports.RequestPurchaseBody{LeadID: leadID})
}

func (f PlatformHTTP) Purchase(t *testing.T, b RegisteredTenant, id string) (int, platformports.PurchaseDto) {
	t.Helper()
	r := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/purchases/"+id, b.AccessToken, nil)
	var dto platformports.PurchaseDto
	_ = json.Unmarshal(r.Body, &dto) // arch-test:ignore-err — a refusal body is not a dto; the status is asserted
	return r.Status, dto
}

func (f PlatformHTTP) WaitPurchase(t *testing.T, b RegisteredTenant, id, want string) platformports.PurchaseDto {
	t.Helper()
	var dto platformports.PurchaseDto
	WaitFor(t, "purchase "+id+" to be "+want, func() bool {
		var st int
		st, dto = f.Purchase(t, b, id)
		return st == http.StatusOK && dto.State == want
	})
	return dto
}

func CreatedID(t *testing.T, r HttpResp) string {
	t.Helper()
	var out struct {
		ID string `json:"id"`
	}
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &out) != nil || out.ID == "" {
		t.Fatalf("purchase request: %d %s", r.Status, r.Body)
	}
	return out.ID
}

func (f PlatformHTTP) WalletUsed(t *testing.T, b RegisteredTenant) int {
	t.Helper()
	w := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil)
	var wallet platformports.LeadWalletResponse
	if err := json.Unmarshal(w.Body, &wallet); err != nil {
		t.Fatalf("wallet %s: %v", w.Body, err)
	}
	return wallet.AllowanceUsed
}

func (f PlatformHTTP) TryAgain(t *testing.T, b RegisteredTenant, id string) {
	t.Helper()
	if r := f.Id.AuthedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases/"+id+"/retry", b.AccessToken, nil); r.Status != http.StatusOK {
		t.Fatalf("try again: %d %s", r.Status, r.Body)
	}
}

var publishSteps sync.Map

// startPublishStep runs, once per pool, the step that publishes a lead when its contact is verified, as cmd/worker wires it.
func (f PlatformHTTP) StartPublishStep(t *testing.T) {
	t.Helper()
	if _, loaded := publishSteps.LoadOrStore(f.Pool, struct{}{}); loaded {
		return
	}
	tx := pg.NewTransactor(f.Pool)
	contacts := platformadapters.NewUnverifiedContactRepository(f.Pool, tx)
	leads := platformadapters.NewPlatformLeadRepository(f.Pool, tx)
	publish := platformsubscribers.NewPublishLeadOnContactVerified(platformcommand.NewPublishLeadHandler(tx, contacts, platformadapters.NewMobileRegistry(f.Pool), leads, platformadapters.NewOutboxEnqueuer(), time.Now))
	s := leadPurchaseStack(t, f.Pool)
	verifyUpload := platformsubscribers.NewVerifyUploadContacts(platformcommand.NewVerifyUploadContactsHandler(
		platformadapters.NewContactUploadReader(f.Pool, tx),
		platformcommand.NewVerifyUploadContactHandler(tx, contacts, platformadapters.NewVerificationCallRepository(f.Pool, tx), platformadapters.NewLeadTierReader(f.Pool), platformadapters.NewOutboxEnqueuer(), time.Now, func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) }), 2))
	s.RunRouter(t, platformsubscribers.SupplyHandlers(publish, verifyUpload, platformsubscribers.NewReverifyLeadOnContactReverified(platformcommand.NewReverifyLeadHandler(leads))))
}

// verifyAndAwaitLead has staff verify the contact (tier standard, consent given) and waits for the worker step to publish
// its lead; it answers the lead's id.
func (f PlatformHTTP) VerifyAndAwaitLead(t *testing.T, opToken, contactID string) string {
	t.Helper()
	path := "/api/v1/platform/unverified-contacts/" + contactID
	r := f.Id.AuthedJSON(t, http.MethodPost, path+"/verify", opToken, platformports.VerifyUnverifiedContactRequest{Tier: "standard", ConsentGiven: true})
	if r.Status != http.StatusOK {
		t.Fatalf("verify: %d %s", r.Status, r.Body)
	}
	return f.AwaitLead(t, opToken, contactID)
}

// awaitLead waits for the worker step to publish the verified contact's lead and answers the lead's id.
func (f PlatformHTTP) AwaitLead(t *testing.T, opToken, contactID string) string {
	t.Helper()
	path := "/api/v1/platform/unverified-contacts/" + contactID
	deadline := time.Now().Add(20 * time.Second)
	for {
		var d platformports.ContactDetailDto
		g := f.Id.AuthedJSON(t, http.MethodGet, path, opToken, nil)
		if g.Status == http.StatusOK && json.Unmarshal(g.Body, &d) == nil && !d.Publishing && d.PlatformLeadID != nil {
			return *d.PlatformLeadID
		}
		if time.Now().After(deadline) {
			t.Fatalf("the lead of contact %s was not published: %d %s", contactID, g.Status, g.Body)
		}
		time.Sleep(100 * time.Millisecond) // arch-test:wait-justified — polls the worker step that publishes the lead; nothing in the API signals it
	}
}
