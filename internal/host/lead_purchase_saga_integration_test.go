//go:build integration

// arch-test:no-timeout-needed — startWiredPostgresForHTTP bounds the container start; each request uses t.Context().
// arch-test:no-synctest — the proofs run the real outbox forwarder, router and adapters against a real
// Postgres; the saga's hops are asynchronous by design and the tests wait on the resource they read.
package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	platformadapters "github.com/leadkart/leadkart-go/internal/platform/adapters"
	platformcommand "github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
	platformsubscribers "github.com/leadkart/leadkart-go/internal/platform/ports/subscribers"
)

// *pgxpool.Pool -> policyStack: the pool's pubsub and its one forwarder

func TestHTTP_Marketplace_BuyFreeEndToEnd(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	lead := f.VerifiedLead(t, op, "Saga Pharmacy")
	b := f.BuyerWithAllowance(t, "sagabuyer", 3)

	id := hosttest.CreatedID(t, f.RequestPurchase(t, b, lead))
	dto := f.WaitPurchase(t, b, id, "confirmed")
	if dto.AmountPaisa == nil || *dto.AmountPaisa != 0 || dto.PricingMode == nil || *dto.PricingMode != "complimentary" || dto.Stalled {
		t.Errorf("purchase = %+v, want confirmed at 0 paisa in complimentary mode", dto)
	}
	w := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil)
	var wallet platformports.LeadWalletResponse
	if err := json.Unmarshal(w.Body, &wallet); err != nil || wallet.AllowanceUsed != 1 {
		t.Errorf("wallet %s: allowance used %d, want 1 (%v)", w.Body, wallet.AllowanceUsed, err)
	}
	// The CRM hop: the purchased lead lands in the buyer's CRM with its name and phone.
	crmLeads := crmadapters.NewCrmLeadRepository(f.Pool, pg.NewTransactor(f.Pool))
	hosttest.WaitFor(t, "the purchased lead in the buyer's CRM", func() bool {
		l, err := crmLeads.GetBySourcePurchaseID(t.Context(), tenancy.ID(b.TenantID), id)
		return err == nil && l.Profile().ContactName == "Saga Pharmacy" && l.Profile().PhoneE164 != ""
	})
	if r := f.RequestPurchase(t, b, lead); r.Status != http.StatusConflict || hosttest.DecodeErrorCode(t, r.Body) != platformports.ErrCodeAlreadyOwned {
		t.Errorf("buying it again: %d %s, want 409 already_owned", r.Status, r.Body)
	}
}

func TestHTTP_Marketplace_ExhaustedAllowanceRefusesTheNextPurchase(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	lead := f.VerifiedLead(t, op, "Decline Pharmacy")
	b := f.BuyerWithAllowance(t, "declinebuyer", 1)
	other := f.BuyerWithAllowance(t, "declineother", 5)

	first := hosttest.CreatedID(t, f.RequestPurchase(t, b, lead))
	f.WaitPurchase(t, b, first, "confirmed")
	// the allowance is used up: the precheck refuses before a slot is taken
	if r := f.RequestPurchase(t, b, lead); r.Status != http.StatusConflict {
		t.Fatalf("second purchase by the same company: %d %s", r.Status, r.Body)
	}
	// another company's purchase is unaffected
	id := hosttest.CreatedID(t, f.RequestPurchase(t, other, lead))
	f.WaitPurchase(t, other, id, "confirmed")
}

func TestHTTP_Marketplace_EarlyRefusalWritesNothing(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	lead := f.VerifiedLead(t, op, "Refusal Pharmacy")
	exhausted := f.BuyerWithAllowance(t, "refbuyer", 1)
	first := hosttest.CreatedID(t, f.RequestPurchase(t, exhausted, lead))
	f.WaitPurchase(t, exhausted, first, "confirmed")
	lead2 := f.VerifiedLead(t, op, "Second Pharmacy")

	r := f.RequestPurchase(t, exhausted, lead2)
	if r.Status != http.StatusConflict || hosttest.DecodeErrorCode(t, r.Body) != "allowance_exhausted" {
		t.Fatalf("exhausted allowance: %d %s, want 409 allowance_exhausted", r.Status, r.Body)
	}
	// nothing was written: the second lead still has its whole sale limit, another company buys it
	other := f.BuyerWithAllowance(t, "refother", 1)
	id := hosttest.CreatedID(t, f.RequestPurchase(t, other, lead2))
	f.WaitPurchase(t, other, id, "confirmed")
}

func TestHTTP_Marketplace_PaidModeUnavailable(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	lead := f.VerifiedLead(t, op, "Paid Pharmacy")
	b := f.Id.RegisterAndLogin(t, "paidbuyer")
	b.AccessToken = f.MintBuyerToken(t, b)
	f.OpenAccount(t, b) // a paid, empty account: paid mode is off until the gateway exists
	r := f.RequestPurchase(t, b, lead)
	if r.Status != http.StatusConflict || hosttest.DecodeErrorCode(t, r.Body) != "paid_mode_unavailable" {
		t.Fatalf("paid account: %d %s, want 409 paid_mode_unavailable", r.Status, r.Body)
	}
}

func TestHTTP_Marketplace_UnlistedIs404SoldOutIs409(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	tx := pg.NewTransactor(f.Pool)
	leads := platformadapters.NewPlatformLeadRepository(f.Pool, tx)
	now := time.Now().UTC() // arch-test:wall-clock — integration fixture; no assertion pins it

	unlisted := f.VerifiedLead(t, op, "Unlisted Pharmacy")
	if err := leads.UpdateByID(t.Context(), platformlead.ID(unlisted), func(l *platformlead.PlatformLead) (bool, error) {
		return true, l.Unlist("duplicate", now)
	}); err != nil {
		t.Fatal(err)
	}
	b := f.BuyerWithAllowance(t, "unlbuyer", 5)
	if r := f.RequestPurchase(t, b, unlisted); r.Status != http.StatusNotFound || hosttest.DecodeErrorCode(t, r.Body) != platformports.ErrCodeLeadNotFound {
		t.Errorf("unlisted lead: %d %s, want 404 lead_not_found", r.Status, r.Body)
	}

	soldOut := f.VerifiedLead(t, op, "Sold Out Pharmacy")
	if err := leads.UpdateByID(t.Context(), platformlead.ID(soldOut), func(l *platformlead.PlatformLead) (bool, error) {
		return true, l.ChangeTier(platformlead.TierPremium, 1, 200000, now)
	}); err != nil {
		t.Fatal(err)
	}
	first := f.BuyerWithAllowance(t, "sobuyer1", 5)
	id := hosttest.CreatedID(t, f.RequestPurchase(t, first, soldOut))
	f.WaitPurchase(t, first, id, "confirmed")
	second := f.BuyerWithAllowance(t, "sobuyer2", 5)
	if r := f.RequestPurchase(t, second, soldOut); r.Status != http.StatusConflict || hosttest.DecodeErrorCode(t, r.Body) != platformports.ErrCodeLeadSoldOut {
		t.Errorf("sold out lead: %d %s, want 409 lead_sold_out", r.Status, r.Body)
	}
}

func TestHTTP_Marketplace_GetPurchaseOnlyTheBuyerWithoutRead(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	lead := f.VerifiedLead(t, op, "Read Pharmacy")
	b := f.BuyerWithAllowance(t, "readbuyer", 2)
	id := hosttest.CreatedID(t, f.RequestPurchase(t, b, lead))
	f.WaitPurchase(t, b, id, "confirmed")

	stranger := f.BuyerWithAllowance(t, "readstranger", 1)
	if st, _ := f.Purchase(t, stranger, id); st != http.StatusNotFound {
		t.Errorf("another company reading the purchase: %d, want 404", st)
	}
	// a colleague holding only the purchase permission reads their own purchases only
	colleague := b
	colleague.MembershipID = ids.NewV7().String()
	colleague.AccessToken = f.MintBuyerTokenWith(t, colleague, permission.IdentityPermissions.Marketplace.Leads.Purchase)
	if st, _ := f.Purchase(t, colleague, id); st != http.StatusNotFound {
		t.Errorf("a purchaser reading a colleague's purchase: %d, want 404", st)
	}
}

func TestHTTP_Marketplace_PurchaseReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	lead := f.VerifiedLead(t, op, "Replay Pharmacy")
	b := f.BuyerWithAllowance(t, "replaybuyer", 5)
	hdr := map[string]string{"X-Command-Id": "0192f7a0-0000-7000-8000-00000000c0de"}
	body := platformports.RequestPurchaseBody{LeadID: lead}
	first := f.Id.DoWithHeaders(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, body, hdr)
	second := f.Id.DoWithHeaders(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, body, hdr)
	if first.Status != http.StatusCreated || second.Status != http.StatusCreated {
		t.Fatalf("first %d %s, replay %d %s", first.Status, first.Body, second.Status, second.Body)
	}
	id := hosttest.CreatedID(t, first)
	f.WaitPurchase(t, b, id, "confirmed")
	w := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil)
	var wallet platformports.LeadWalletResponse
	if err := json.Unmarshal(w.Body, &wallet); err != nil || wallet.AllowanceUsed != 1 {
		t.Errorf("wallet %s: allowance used %d, want 1 (a replayed command writes once)", w.Body, wallet.AllowanceUsed)
	}
}

// "Try again" re-sends a pending purchase's request by its id (ADR 0086 section 5). Both requests reach the account,
// which answers the purchase once: one use of the allowance, one confirmed purchase.
func TestHTTP_Marketplace_TryAgainChargesOnce(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	lead := f.VerifiedLead(t, op, "Retry Pharmacy")
	b := f.BuyerWithAllowance(t, "retrybuyer", 3)
	id := hosttest.CreatedID(t, f.RequestPurchase(t, b, lead)) // no worker yet: the purchase stays pending
	path := "/api/v1/marketplace/purchases/" + id + "/retry"

	stranger := f.BuyerWithAllowance(t, "retrystranger", 3)
	if r := f.Id.AuthedJSON(t, http.MethodPost, path, stranger.AccessToken, nil); r.Status != http.StatusNotFound {
		t.Fatalf("another company's try again: %d %s, want 404", r.Status, r.Body)
	}
	r := f.Id.AuthedJSON(t, http.MethodPost, path, b.AccessToken, nil)
	var dto platformports.PurchaseDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &dto) != nil || dto.State != "pending" || dto.ID != id {
		t.Fatalf("try again: %d %s, want 200 with the pending purchase", r.Status, r.Body)
	}

	hosttest.StartLeadPurchaseStack(t, f.Pool)
	f.WaitPurchase(t, b, id, "confirmed")
	w := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil)
	var wallet platformports.LeadWalletResponse
	if err := json.Unmarshal(w.Body, &wallet); err != nil || wallet.AllowanceUsed != 1 {
		t.Errorf("wallet %s: allowance used %d, want 1 (the account answers a purchase once)", w.Body, wallet.AllowanceUsed)
	}
	if r := f.Id.AuthedJSON(t, http.MethodPost, path, b.AccessToken, nil); r.Status != http.StatusOK {
		t.Errorf("try again on a confirmed purchase: %d %s, want 200 (the lead is published again)", r.Status, r.Body)
	}
}

const (
	stepCharge  = platformsubscribers.HandlerChargeAccountOnPurchaseRequested
	stepConfirm = platformsubscribers.HandlerConfirmPurchaseOnCharged
	stepFail    = platformsubscribers.HandlerFailPurchaseOnDeclined
)

// C1, loss 1: the request never reached the account. Try again sends it; the purchase confirms, charged once.
func TestHTTP_Marketplace_LostRequestHealsByTryAgain(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseSteps(t, f.Pool, stepConfirm, stepFail) // nobody answers requests
	op := f.MintPlatformOperatorToken(t)
	lead := f.VerifiedLead(t, op, "Lost Request Pharmacy")
	b := f.BuyerWithAllowance(t, "lostreq", 3)
	id := hosttest.CreatedID(t, f.RequestPurchase(t, b, lead))
	if st, dto := f.Purchase(t, b, id); st != http.StatusOK || dto.State != "pending" {
		t.Fatalf("purchase %d %+v, want pending", st, dto)
	}

	hosttest.StartLeadPurchaseSteps(t, f.Pool, stepCharge) // the account is back
	f.TryAgain(t, b, id)
	f.WaitPurchase(t, b, id, "confirmed")
	if used := f.WalletUsed(t, b); used != 1 {
		t.Errorf("allowance used %d, want 1", used)
	}
}

// C1, loss 2: the account charged, but its answer never reached the lead. Try again makes the account repeat the recorded
// answer: the lead confirms, and the company is charged once.
func TestHTTP_Marketplace_LostChargeAnswerHealsByTryAgain(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseSteps(t, f.Pool, stepCharge, stepFail) // nobody applies a charge
	op := f.MintPlatformOperatorToken(t)
	lead := f.VerifiedLead(t, op, "Lost Charge Pharmacy")
	b := f.BuyerWithAllowance(t, "lostchg", 3)
	id := hosttest.CreatedID(t, f.RequestPurchase(t, b, lead))
	hosttest.WaitFor(t, "the account to charge", func() bool { return f.WalletUsed(t, b) == 1 })
	if st, dto := f.Purchase(t, b, id); st != http.StatusOK || dto.State != "pending" {
		t.Fatalf("purchase %d %+v, want pending while the answer is lost", st, dto)
	}

	hosttest.StartLeadPurchaseSteps(t, f.Pool, stepConfirm)
	f.TryAgain(t, b, id)
	f.WaitPurchase(t, b, id, "confirmed")
	if used := f.WalletUsed(t, b); used != 1 {
		t.Errorf("allowance used %d, want 1: the repeat must not charge again", used)
	}
}

// C1, loss 3, and the decline end to end: two requests pass the precheck while the allowance covers one; the account
// charges the first and declines the second; the decline's answer is lost. Try again repeats it: the second purchase fails,
// the slot is released, and nothing more is charged, even after staff raise the allowance.
func TestHTTP_Marketplace_LostDeclineAnswerHealsByTryAgain(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	first := f.VerifiedLead(t, op, "Decline One Pharmacy")
	second := f.VerifiedLead(t, op, "Decline Two Pharmacy")
	b := f.Id.RegisterAndLogin(t, "lostdec")
	b.AccessToken = f.MintBuyerToken(t, b)
	f.SeedAllowance(t, b.TenantID, 1)
	// both requests are taken while the allowance is not yet used (the precheck passes), as two tabs would; the worker is
	// not running yet, so both wait in the outbox
	idA := hosttest.CreatedID(t, f.RequestPurchase(t, b, first))
	idB := hosttest.CreatedID(t, f.RequestPurchase(t, b, second))

	hosttest.StartLeadPurchaseSteps(t, f.Pool, stepCharge, stepConfirm) // nobody applies a decline
	var won, lost string
	hosttest.WaitFor(t, "one purchase to confirm", func() bool {
		for _, id := range []string{idA, idB} {
			if _, dto := f.Purchase(t, b, id); dto.State == "confirmed" {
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
	hosttest.WaitFor(t, "the account to answer both", func() bool {
		_, errA := f.Accounts.GetEntryByPurchase(t.Context(), leadaccount.TenantID(b.TenantID), idA)
		_, errB := f.Accounts.GetEntryByPurchase(t.Context(), leadaccount.TenantID(b.TenantID), idB)
		return errA == nil && errB == nil
	})
	if st, dto := f.Purchase(t, b, lost); st != http.StatusOK || dto.State != "pending" {
		t.Fatalf("declined purchase %d %+v, want pending while the decline is lost", st, dto)
	}

	hosttest.StartLeadPurchaseSteps(t, f.Pool, stepFail)
	f.TryAgain(t, b, lost)
	dto := f.WaitPurchase(t, b, lost, "failed")
	if dto.FailureCode == nil || *dto.FailureCode != "allowance_exhausted" {
		t.Errorf("failure code %v, want allowance_exhausted", dto.FailureCode)
	}
	if used := f.WalletUsed(t, b); used != 1 {
		t.Errorf("allowance used %d, want 1", used)
	}
	// a failed purchase is final: Try again refuses it
	if r := f.Id.AuthedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases/"+lost+"/retry", b.AccessToken, nil); r.Status != http.StatusConflict || hosttest.DecodeErrorCode(t, r.Body) != platformports.ErrCodeNotPending {
		t.Errorf("try again on a failed purchase: %d %s, want 409 not_pending", r.Status, r.Body)
	}
}

// A charge whose answer cannot be queued rolls back with it: no ledger entry and no allowance used stay behind, so Try
// again charges it afresh (the ledger is unique on the purchase and would otherwise hide the lost answer).
func TestHTTP_Marketplace_AnAnswerThatCannotBeQueuedLeavesNoEntry(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	b := f.BuyerWithAllowance(t, "rollbackbuyer", 3)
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
	w := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil)
	var wallet platformports.LeadWalletResponse
	if json.Unmarshal(w.Body, &wallet) != nil || wallet.AllowanceUsed != 0 {
		t.Errorf("wallet %s: allowance used %d, want 0 (the charge rolled back)", w.Body, wallet.AllowanceUsed)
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
func TestHTTP_Marketplace_AnOperatorScopedByHeaderReadsThePurchase(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	lead := f.VerifiedLead(t, op, "Scoped Pharmacy")
	b := f.BuyerWithAllowance(t, "scopedbuyer", 3)
	id := hosttest.CreatedID(t, f.RequestPurchase(t, b, lead))
	f.WaitPurchase(t, b, id, "confirmed")

	reader := hosttest.MintOperatorJWTExact(t, f.Id, "", []string{permission.IdentityPermissions.Marketplace.Purchases.Read, permission.IdentityPermissions.Platform.TenantsView}, true)
	r := f.Id.DoWithHeaders(t, http.MethodGet, "/api/v1/marketplace/purchases/"+id, reader, nil, map[string]string{"X-Tenant-Id": b.TenantID})
	var dto platformports.PurchaseDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &dto) != nil || dto.ID != id {
		t.Fatalf("scoped read: %d %s, want the company's purchase", r.Status, r.Body)
	}
}

// A Try again on a confirmed purchase publishes the lead to the buyer's CRM again while the CRM link is not recorded; the CRM
// ingests by purchase id, so the buyer still has one CRM lead for it, and the allowance is not spent again.
func TestHTTP_Marketplace_TryAgainOnAConfirmedPurchaseLeavesOneCRMLead(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	lead := f.VerifiedLead(t, op, "Twice Pharmacy")
	b := f.BuyerWithAllowance(t, "twicebuyer", 3)
	id := hosttest.CreatedID(t, f.RequestPurchase(t, b, lead))
	f.WaitPurchase(t, b, id, "confirmed")
	crmLeads := crmadapters.NewCrmLeadRepository(f.Pool, pg.NewTransactor(f.Pool))
	hosttest.WaitFor(t, "the purchased lead in the buyer's CRM", func() bool {
		_, err := crmLeads.GetBySourcePurchaseID(t.Context(), tenancy.ID(b.TenantID), id)
		return err == nil
	})

	f.TryAgain(t, b, id)
	f.TryAgain(t, b, id)
	hosttest.WaitFor(t, "the republished events are all handled", func() bool {
		return len(messagingtest.DrainOutbox(t.Context(), t, f.Pool)) == 0
	})

	// the CRM holds the one lead of the purchase (the table is unique on it), and no republished delivery was dead-lettered
	if _, err := crmLeads.GetBySourcePurchaseID(t.Context(), tenancy.ID(b.TenantID), id); err != nil {
		t.Fatalf("the CRM lead of the purchase: %v", err)
	}
	if n := messagingtest.DeadLetterCount(t.Context(), t, f.Pool, crmsubscribers.HandlerIngestLeadPurchased); n != 0 {
		t.Errorf("%d dead letters of the CRM ingest, want none: a lead already there is a no-op", n)
	}
	if used := f.WalletUsed(t, b); used != 1 {
		t.Errorf("allowance used = %d, want 1: Try again spends nothing", used)
	}
}

// *pgxpool.Pool -> struct{}: the pool already runs the publish step
