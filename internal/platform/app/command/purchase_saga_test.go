package command_test

import (
	"context"
	"errors"
	"github.com/stretchr/testify/require"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

// sagaFixture is the three steps of the purchase saga over the fakes. The test drives each step by hand, as the
// subscribers do from the events.
type sagaFixture struct {
	leads    *platformtest.FakePlatformLeadRepository
	accounts *platformtest.FakeLeadAccountRepository
	outbox   *platformtest.FakeOutbox
	holds    *platformtest.FakeTenantLeadPhones
	request  command.RequestPurchaseHandler
	charge   command.ChargeAccountHandler
	retry    command.RetryPurchaseHandler
	confirm  command.ConfirmPurchaseHandler
	fail     command.FailPurchaseHandler
}

func newSaga(t *testing.T) sagaFixture {
	t.Helper()
	leads := platformtest.NewFakePlatformLeadRepository()
	accounts := platformtest.NewFakeLeadAccountRepository()
	outbox := platformtest.NewFakeOutbox()
	holds := platformtest.NewFakeTenantLeadPhones()
	uow := platformtest.NewFakeUnitOfWork(accounts, leads, outbox)
	return sagaFixture{
		leads: leads, accounts: accounts, outbox: outbox, holds: holds,
		request: command.NewRequestPurchaseHandler(leads, holds, nowFunc, func() platformlead.PurchaseID { return platformlead.PurchaseID(ids.NewV7().String()) }),
		charge:  command.NewChargeAccountHandler(uow, accounts, outbox, nowFunc),
		retry:   command.NewRetryPurchaseHandler(uow, leads, outbox, nowFunc),
		confirm: command.NewConfirmPurchaseHandler(uow, leads, outbox, nowFunc),
		fail:    command.NewFailPurchaseHandler(leads, nowFunc),
	}
}

func (f sagaFixture) chargeCmd(lead platformlead.ID, tenant platformlead.TenantID, p platformlead.PurchaseID) command.ChargeAccountCommand {
	return command.ChargeAccountCommand{PurchaseID: p, PlatformLeadID: lead, TenantID: tenant, ListPricePaisa: 50000}
}

func eventsOf[T integrationevents.Event](f sagaFixture) []T {
	var out []T
	for _, e := range f.outbox.Events {
		if v, ok := e.(T); ok {
			out = append(out, v)
		}
	}
	return out
}

func TestRequestPurchase_HoldsASlot(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	leadID := seedAvailableLead(t, f.leads)
	tenant := platformlead.TenantID(ids.NewV7().String())

	out, err := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: tenant, MembershipID: buyer()})
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	l, _ := f.leads.GetByID(t.Context(), leadID)
	p, ok := l.Purchase(out.PurchaseID)
	if !ok || p.State() != platformlead.PurchasePending || l.PurchaseCount() != 1 {
		t.Fatalf("purchase %+v count %d, want one pending purchase holding a slot", p, l.PurchaseCount())
	}
	if _, ok := f.leads.DrainedEvents[len(f.leads.DrainedEvents)-1].(platformlead.PurchaseRequestedEvent); !ok {
		t.Errorf("the request must record PurchaseRequestedEvent, got %T", f.leads.DrainedEvents[len(f.leads.DrainedEvents)-1])
	}
}

func TestRequestPurchase_RefusalsKeepTheirSentinels(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	tenant := platformlead.TenantID(ids.NewV7().String())
	if _, err := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: platformlead.ID(ids.NewV7().String()), TenantID: tenant, MembershipID: buyer()}); !errors.Is(err, command.ErrLeadNotFound) {
		t.Errorf("unknown lead: %v, want ErrLeadNotFound", err)
	}
	leadID := seedLeadWithSaleLimit(t, f.leads, 1)
	cmd := command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: tenant, MembershipID: buyer()}
	if _, err := f.request.Handle(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	if _, err := f.request.Handle(t.Context(), cmd); !errors.Is(err, platformlead.ErrPurchasePending) {
		t.Errorf("second request while pending: %v, want ErrPurchasePending", err)
	}
	other := command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: platformlead.TenantID(ids.NewV7().String()), MembershipID: buyer()}
	if _, err := f.request.Handle(t.Context(), other); !errors.Is(err, platformlead.ErrSoldOut) {
		t.Errorf("request on a lead whose last slot is pending: %v, want ErrSoldOut", err)
	}
}

func TestChargeAccount_ComplimentaryEnqueuesCharged(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	tenant := platformlead.TenantID(ids.NewV7().String())
	seedAllowance(t, f.accounts, tenant, intp(3))
	leadID := seedAvailableLead(t, f.leads)
	p := platformlead.PurchaseID(ids.NewV7().String())

	if err := f.charge.Handle(t.Context(), f.chargeCmd(leadID, tenant, p)); err != nil {
		t.Fatalf("charge: %v", err)
	}
	got := eventsOf[integrationevents.LeadPurchaseChargedV1](f)
	if len(got) != 1 || got[0].PurchaseID != p.String() || got[0].PricingMode != "complimentary" || got[0].AmountPaisa != 0 || got[0].TenantIDClaim.String() != tenant.String() {
		t.Fatalf("charged events = %+v", got)
	}
}

func TestChargeAccount_DeclinesWithCode(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	tenant := platformlead.TenantID(ids.NewV7().String())
	seedAllowance(t, f.accounts, tenant, intp(1))
	leadID := seedAvailableLead(t, f.leads)
	first, second := platformlead.PurchaseID(ids.NewV7().String()), platformlead.PurchaseID(ids.NewV7().String())

	for _, p := range []platformlead.PurchaseID{first, second} {
		if err := f.charge.Handle(t.Context(), f.chargeCmd(leadID, tenant, p)); err != nil {
			t.Fatalf("charge %s: a refusal is an answer, not an error: %v", p, err)
		}
	}
	declined := eventsOf[integrationevents.LeadPurchaseDeclinedV1](f)
	if len(declined) != 1 || declined[0].PurchaseID != second.String() || declined[0].Code != "allowance_exhausted" {
		t.Fatalf("declined events = %+v, want one allowance_exhausted for the second purchase", declined)
	}
}

func TestChargeAccount_ReplayChargesOnceAndRepeatsTheAnswer(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	tenant := platformlead.TenantID(ids.NewV7().String())
	seedAllowance(t, f.accounts, tenant, intp(5))
	leadID := seedAvailableLead(t, f.leads)
	p := platformlead.PurchaseID(ids.NewV7().String())

	for range 3 {
		if err := f.charge.Handle(t.Context(), f.chargeCmd(leadID, tenant, p)); err != nil {
			t.Fatalf("charge: %v", err)
		}
	}
	a, _ := f.accounts.GetByTenant(t.Context(), leadaccount.TenantID(tenant.String()))
	charged := eventsOf[integrationevents.LeadPurchaseChargedV1](f)
	if a.AllowanceUsed() != 1 || len(f.outbox.Events) != 3 || len(charged) != 3 {
		t.Errorf("allowance used %d, events %d; want 1 and 3 (a redelivery charges nothing and repeats the recorded answer)", a.AllowanceUsed(), len(f.outbox.Events))
	}
	for _, c := range charged {
		if c.PurchaseID != p.String() || c.PricingMode != "complimentary" || c.AmountPaisa != 0 || c.ListPricePaisa != 50000 {
			t.Errorf("repeated answer = %+v, want the recorded one", c)
		}
	}
}

// The account's answer is final, a refusal too (ruling 7 as corrected in fix wave 1). After a decline, staff raise the
// allowance and the same request is delivered again: the purchase stays declined, nothing is charged, the allowance is as
func TestChargeAccount_DeclineIsFinalEvenAfterTheAllowanceIsRaised(t *testing.T) {
	// it was, and the recorded decline is repeated so a lost answer heals.
	t.Parallel()
	f := newSaga(t)
	tenant := platformlead.TenantID(ids.NewV7().String())
	seedAllowance(t, f.accounts, tenant, intp(1))
	leadID := seedAvailableLead(t, f.leads)
	taken := platformlead.PurchaseID(ids.NewV7().String())
	declined := platformlead.PurchaseID(ids.NewV7().String())
	for _, p := range []platformlead.PurchaseID{taken, declined} {
		if err := f.charge.Handle(t.Context(), f.chargeCmd(leadID, tenant, p)); err != nil {
			t.Fatal(err)
		}
	}
	// staff raise the allowance
	e, err := leadaccount.NewEntitlement(leadaccount.ModeComplimentary, intp(10), nil, nil, leadaccount.BusinessDay(nowFunc()))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.accounts.UpdateByID(t.Context(), leadaccount.TenantID(tenant.String()), func(a *leadaccount.LeadAccount) (bool, error) {
		return true, a.ChangeEntitlement(e, ids.NewV7().String(), "raised", nowFunc())
	}); err != nil {
		t.Fatal(err)
	}
	f.outbox.Reset()

	// the declined request is delivered again
	if err := f.charge.Handle(t.Context(), f.chargeCmd(leadID, tenant, declined)); err != nil {
		t.Fatalf("redelivered request: %v", err)
	}
	a, _ := f.accounts.GetByTenant(t.Context(), leadaccount.TenantID(tenant.String()))
	if a.AllowanceUsed() != 1 {
		t.Errorf("allowance used = %d, want 1: the redelivery charged a purchase the account had declined", a.AllowanceUsed())
	}
	if d := eventsOf[integrationevents.LeadPurchaseDeclinedV1](f); len(f.outbox.Events) != 1 || len(d) != 1 || d[0].Code != "allowance_exhausted" || d[0].PurchaseID != declined.String() {
		t.Errorf("the redelivery enqueued %+v, want the recorded decline once", f.outbox.Events)
	}
	var declinedEntries int
	for _, en := range f.accounts.Entries {
		if en.PurchaseID == declined.String() && en.Kind == leadaccount.EntryDeclined && en.Code == "allowance_exhausted" {
			declinedEntries++
		}
	}
	if declinedEntries != 1 || len(f.accounts.Entries) != 2 {
		t.Errorf("ledger = %+v, want the first charge and one declined entry", f.accounts.Entries)
	}
}

func TestChargeAccount_AMalformedRequestIsAnErrorNotADecline(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	tenant := platformlead.TenantID(ids.NewV7().String())
	seedAllowance(t, f.accounts, tenant, intp(1))
	if err := f.charge.Handle(t.Context(), command.ChargeAccountCommand{PurchaseID: "nope", PlatformLeadID: platformlead.ID(ids.NewV7().String()), TenantID: tenant, ListPricePaisa: 1}); err == nil {
		t.Fatal("a malformed request must be an error")
	}
	if len(f.outbox.Events) != 0 || len(f.accounts.Entries) != 0 {
		t.Error("nothing is recorded or enqueued for a malformed request")
	}
}

func TestConfirmPurchase_EnqueuesLeadPurchasedOnceAndReplayIsANoOp(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	leadID := seedAvailableLead(t, f.leads)
	tenant := platformlead.TenantID(ids.NewV7().String())
	member := buyer()
	out, err := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: tenant, MembershipID: member})
	if err != nil {
		t.Fatal(err)
	}
	cmd := command.ConfirmPurchaseCommand{PlatformLeadID: leadID, PurchaseID: out.PurchaseID, PricingMode: "complimentary", AmountPaisa: 0}
	for range 2 {
		if err := f.confirm.Handle(t.Context(), cmd); err != nil {
			t.Fatalf("confirm: %v", err)
		}
	}
	got := eventsOf[integrationevents.LeadPurchasedV1](f)
	if len(got) != 1 {
		t.Fatalf("LeadPurchasedV1 events = %d, want exactly 1 (the replay enqueues nothing)", len(got))
	}
	e := got[0]
	if e.PurchaseID != out.PurchaseID.String() || e.PricingMode != "complimentary" || e.Tier != "standard" || e.ListPricePaisa != 50000 ||
		e.PurchasedByMembershipID != member.String() || e.LeadSnapshot.ContactName != "Test Pharma" {
		t.Errorf("LeadPurchasedV1 = %+v", e)
	}
}

func TestFailPurchase_ReleasesTheSlotAndReplayIsANoOp(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	leadID := seedAvailableLead(t, f.leads)
	out, _ := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: platformlead.TenantID(ids.NewV7().String()), MembershipID: buyer()})
	cmd := command.FailPurchaseCommand{PlatformLeadID: leadID, PurchaseID: out.PurchaseID, Code: "allowance_exhausted"}
	for range 2 {
		if err := f.fail.Handle(t.Context(), cmd); err != nil {
			t.Fatalf("fail: %v", err)
		}
	}
	l, _ := f.leads.GetByID(t.Context(), leadID)
	p, _ := l.Purchase(out.PurchaseID)
	if p.State() != platformlead.PurchaseFailed || l.PurchaseCount() != 0 {
		t.Errorf("state %q count %d, want failed and the slot released once", p.State(), l.PurchaseCount())
	}
}

// Ruling 8: the opposite answer is an error (a dead letter, visible), never a silent no-op.
func TestSettle_TheOppositeAnswerIsAnError(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	leadID := seedAvailableLead(t, f.leads)
	tenant := platformlead.TenantID(ids.NewV7().String())
	failed, _ := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: tenant, MembershipID: buyer()})
	if err := f.fail.Handle(t.Context(), command.FailPurchaseCommand{PlatformLeadID: leadID, PurchaseID: failed.PurchaseID, Code: "allowance_exhausted"}); err != nil {
		t.Fatal(err)
	}
	if err := f.confirm.Handle(t.Context(), command.ConfirmPurchaseCommand{PlatformLeadID: leadID, PurchaseID: failed.PurchaseID, PricingMode: "complimentary"}); !errors.Is(err, platformlead.ErrPurchaseSettled) {
		t.Errorf("confirm a failed purchase: %v, want ErrPurchaseSettled", err)
	}
	confirmed, _ := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: tenant, MembershipID: buyer()})
	if err := f.confirm.Handle(t.Context(), command.ConfirmPurchaseCommand{PlatformLeadID: leadID, PurchaseID: confirmed.PurchaseID, PricingMode: "complimentary"}); err != nil {
		t.Fatal(err)
	}
	if err := f.fail.Handle(t.Context(), command.FailPurchaseCommand{PlatformLeadID: leadID, PurchaseID: confirmed.PurchaseID, Code: "x"}); !errors.Is(err, platformlead.ErrPurchaseSettled) {
		t.Errorf("fail a confirmed purchase: %v, want ErrPurchaseSettled", err)
	}
}

func TestPurchaseSaga_ComplimentaryConfirms(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	tenant := platformlead.TenantID(ids.NewV7().String())
	seedAllowance(t, f.accounts, tenant, intp(2))
	leadID := seedAvailableLead(t, f.leads)
	out, err := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: tenant, MembershipID: buyer()})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.charge.Handle(t.Context(), f.chargeCmd(leadID, tenant, out.PurchaseID)); err != nil {
		t.Fatal(err)
	}
	ch := eventsOf[integrationevents.LeadPurchaseChargedV1](f)[0]
	if err := f.confirm.Handle(t.Context(), command.ConfirmPurchaseCommand{PlatformLeadID: leadID, PurchaseID: out.PurchaseID, PricingMode: ch.PricingMode, AmountPaisa: ch.AmountPaisa}); err != nil {
		t.Fatal(err)
	}
	l, _ := f.leads.GetByID(t.Context(), leadID)
	p, _ := l.Purchase(out.PurchaseID)
	if p.State() != platformlead.PurchaseConfirmed || p.AmountPaisa() == nil || *p.AmountPaisa() != 0 || l.PurchaseCount() != 1 {
		t.Errorf("purchase %+v count %d, want confirmed at 0 paisa holding one slot", p.Snapshot(), l.PurchaseCount())
	}
}

func TestPurchaseSaga_DeclineReleasesTheSlot(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	tenant := platformlead.TenantID(ids.NewV7().String())
	seedAllowance(t, f.accounts, tenant, intp(0+1))
	leadID := seedAvailableLead(t, f.leads)
	// use up the one unit
	if err := f.charge.Handle(t.Context(), f.chargeCmd(leadID, tenant, platformlead.PurchaseID(ids.NewV7().String()))); err != nil {
		t.Fatal(err)
	}
	out, _ := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: tenant, MembershipID: buyer()})
	if err := f.charge.Handle(t.Context(), f.chargeCmd(leadID, tenant, out.PurchaseID)); err != nil {
		t.Fatal(err)
	}
	d := eventsOf[integrationevents.LeadPurchaseDeclinedV1](f)[0]
	if err := f.fail.Handle(t.Context(), command.FailPurchaseCommand{PlatformLeadID: leadID, PurchaseID: out.PurchaseID, Code: d.Code}); err != nil {
		t.Fatal(err)
	}
	l, _ := f.leads.GetByID(t.Context(), leadID)
	p, _ := l.Purchase(out.PurchaseID)
	if p.State() != platformlead.PurchaseFailed || p.FailureCode() != "allowance_exhausted" || l.PurchaseCount() != 0 {
		t.Errorf("purchase %+v count %d, want failed with the code and the slot back", p.Snapshot(), l.PurchaseCount())
	}
}

// A charge whose answer cannot be queued is rolled back with it: no ledger entry stays behind to hide the lost answer
// (the ledger is unique on the purchase, so a stray entry would repeat an answer nobody sent).
func TestChargeAccount_AnAnswerThatCannotBeQueuedLeavesNoEntry(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	tenant := platformlead.TenantID(ids.NewV7().String())
	seedAllowance(t, f.accounts, tenant, intp(5))
	leadID := seedAvailableLead(t, f.leads)
	p := platformlead.PurchaseID(ids.NewV7().String())
	uow := platformtest.NewFakeUnitOfWork(f.accounts, f.leads, f.outbox)
	h := command.NewChargeAccountHandler(uow, f.accounts, failingOutbox{}, nowFunc)

	if err := h.Handle(t.Context(), f.chargeCmd(leadID, tenant, p)); err == nil {
		t.Fatal("charge with a failing outbox answered nil")
	}
	a, _ := f.accounts.GetByTenant(t.Context(), leadaccount.TenantID(tenant.String()))
	if a.AllowanceUsed() != 0 || len(f.accounts.Entries) != 0 {
		t.Errorf("allowance used %d, entries %d; want 0 and 0 (rolled back with the answer)", a.AllowanceUsed(), len(f.accounts.Entries))
	}
	if err := f.charge.Handle(t.Context(), f.chargeCmd(leadID, tenant, p)); err != nil {
		t.Fatal(err)
	}
	if got := len(eventsOf[integrationevents.LeadPurchaseChargedV1](f)); got != 1 {
		t.Errorf("charged events after the retry = %d, want 1", got)
	}
}

type failingOutbox struct{}

func (failingOutbox) EnqueueInTx(context.Context, ...integrationevents.Event) error {
	return errors.New("outbox down")
}

// The clock is read inside the account lock: a worker that waited for the lock stamps the answer after the one that held it.
func TestChargeAccount_ReadsTheClockInsideTheAccountLock(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	tenant := platformlead.TenantID(ids.NewV7().String())
	seedAllowance(t, f.accounts, tenant, intp(5))
	leadID := seedAvailableLead(t, f.leads)
	var calls int
	var inside bool
	spy := spyAccounts{FakeLeadAccountRepository: f.accounts, inside: &inside}
	uow := platformtest.NewFakeUnitOfWork(f.accounts, f.leads, f.outbox)
	h := command.NewChargeAccountHandler(uow, spy, f.outbox, func() time.Time {
		calls++
		if !inside {
			t.Error("the clock was read outside the account lock")
		}
		return nowFunc()
	})
	if err := h.Handle(t.Context(), f.chargeCmd(leadID, tenant, platformlead.PurchaseID(ids.NewV7().String()))); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("clock reads = %d, want 1", calls)
	}
}

// spyAccounts marks the span of UpdateByID's callback, the fake's stand-in for the row lock.
type spyAccounts struct {
	*platformtest.FakeLeadAccountRepository
	inside *bool
}

func (s spyAccounts) UpdateByID(ctx context.Context, id leadaccount.TenantID, fn func(*leadaccount.LeadAccount) (bool, error)) error {
	return s.FakeLeadAccountRepository.UpdateByID(ctx, id, func(a *leadaccount.LeadAccount) (bool, error) {
		*s.inside = true
		defer func() { *s.inside = false }()
		return fn(a)
	})
}

// A lead whose number the company's CRM already holds is refused until the buyer confirms; the refusal takes no slot.
func TestRequestPurchase_InCrmNeedsConfirmation(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	leadID := seedAvailableLead(t, f.leads)
	tenant := platformlead.TenantID(ids.NewV7().String())
	f.holds.Hold(tenant, leadID)
	cmd := command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: tenant, MembershipID: buyer()}

	_, err := f.request.Handle(t.Context(), cmd)
	require.ErrorIs(t, err, command.ErrLeadInCrm)
	l, _ := f.leads.GetByID(t.Context(), leadID)
	require.Zero(t, l.PurchaseCount(), "the refusal must not take a slot")

	cmd.ConfirmInCrm = true
	out, err := f.request.Handle(t.Context(), cmd)
	require.NoError(t, err)
	l, _ = f.leads.GetByID(t.Context(), leadID)
	_, ok := l.Purchase(out.PurchaseID)
	require.True(t, ok)
	require.Equal(t, 1, l.PurchaseCount())
}

// The lead's own refusals come first: an unlisted lead is not found whether or not the company holds its number, and a company
// that holds another number is not asked to confirm.
func TestRequestPurchase_InCrmRefusalComesAfterTheLeadsOwn(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	tenant := platformlead.TenantID(ids.NewV7().String())
	soldOut := seedLeadWithSaleLimit(t, f.leads, 1)
	_, err := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: soldOut, TenantID: platformlead.TenantID(ids.NewV7().String()), MembershipID: buyer()})
	require.NoError(t, err)
	f.holds.Hold(tenant, soldOut)
	_, err = f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: soldOut, TenantID: tenant, MembershipID: buyer()})
	require.ErrorIs(t, err, platformlead.ErrSoldOut)

	free := seedAvailableLead(t, f.leads)
	_, err = f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: free, TenantID: tenant, MembershipID: buyer()})
	require.NoError(t, err, "a number the company does not hold needs no confirmation")
}

// A projection that cannot answer fails the request: the buyer is not let through unasked.
func TestRequestPurchase_AProjectionFailureFailsTheRequest(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	leadID := seedAvailableLead(t, f.leads)
	f.holds.Err = errors.New("projection unavailable")
	_, err := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: platformlead.TenantID(ids.NewV7().String()), MembershipID: buyer()})
	require.Error(t, err)
	l, _ := f.leads.GetByID(t.Context(), leadID)
	require.Zero(t, l.PurchaseCount())
}

// The member the buyer names rides the purchase: the request event, the stored purchase and the purchased event all carry
// it, so the CRM can hand the bought lead over without asking the buyer again.
func TestRequestPurchase_TheAssigneeRidesThePurchase(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	leadID := seedAvailableLead(t, f.leads)
	tenant := platformlead.TenantID(ids.NewV7().String())
	rep := buyer()
	out, err := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: tenant, MembershipID: buyer(), AssignToMembershipID: rep})
	require.NoError(t, err)

	l, _ := f.leads.GetByID(t.Context(), leadID)
	p, ok := l.Purchase(out.PurchaseID)
	require.True(t, ok)
	require.Equal(t, rep, p.AssignToMembershipID())

	require.NoError(t, f.confirm.Handle(t.Context(), command.ConfirmPurchaseCommand{PlatformLeadID: leadID, PurchaseID: out.PurchaseID, PricingMode: "complimentary"}))
	got := eventsOf[integrationevents.LeadPurchasedV1](f)
	require.Len(t, got, 1)
	require.Equal(t, rep.String(), got[0].AssignToMembershipID)
}

// A purchase with no assignee carries none: the lead lands in the company's pool as before.
func TestRequestPurchase_NoAssigneeCarriesNone(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	leadID := seedAvailableLead(t, f.leads)
	out, err := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: platformlead.TenantID(ids.NewV7().String()), MembershipID: buyer()})
	require.NoError(t, err)
	require.NoError(t, f.confirm.Handle(t.Context(), command.ConfirmPurchaseCommand{PlatformLeadID: leadID, PurchaseID: out.PurchaseID, PricingMode: "complimentary"}))
	got := eventsOf[integrationevents.LeadPurchasedV1](f)
	require.Len(t, got, 1)
	require.Empty(t, got[0].AssignToMembershipID)
}

// The buyer's acknowledgement that they bought a number their CRM already holds is kept on the (final) purchase.
func TestRequestPurchase_KeepsTheInCrmConfirmation(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	leadID := seedAvailableLead(t, f.leads)
	tenant := platformlead.TenantID(ids.NewV7().String())
	f.holds.Hold(tenant, leadID)
	out, err := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: tenant, MembershipID: buyer(), ConfirmInCrm: true})
	require.NoError(t, err)
	l, _ := f.leads.GetByID(t.Context(), leadID)
	p, ok := l.Purchase(out.PurchaseID)
	require.True(t, ok)
	require.True(t, p.ConfirmedInCrm())
}
