//go:build integration

// arch-test:no-synctest — the writers block on real Postgres locks across the wire protocol, which a virtual clock cannot advance.
// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the package's shared
// testcontainer, whose startup is bounded in TestMain.
// arch-test:no-parallel — the tests share the database with the lock tests of this package.
//
// Races of the purchase saga and of the lead account's creation, on real Postgres with the real handlers (ADR 0086):
// a Try again that meets the original delivery of the request, several Try again requests at once, and staff creating an account
// while the registration event does. The first writer's transaction is held open, Postgres is shown to queue the second on
// the lock under test (pgtest.RequireQueued), and the outcome is read from the ledger and the outbox.

package adapters_test

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// holdingAccounts parks a writer inside the account's lock until released, and reports its backend; the handler under it is
// the production one.
type holdingAccounts struct {
	leadaccount.Repository
	in      chan struct{}
	holder  chan uint32
	release chan struct{}
}

func (h holdingAccounts) UpdateByID(ctx context.Context, id leadaccount.TenantID, fn func(*leadaccount.LeadAccount) (bool, error)) error {
	return h.Repository.UpdateByID(ctx, id, func(a *leadaccount.LeadAccount) (bool, error) {
		tx, _ := pg.TxFromContext(ctx)
		h.holder <- tx.Conn().PgConn().PID()
		close(h.in)
		select {
		case <-h.release:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		return fn(a)
	})
}

// signallingAccounts closes passed when its writer is inside the account's lock (the second writer went through).
type signallingAccounts struct {
	leadaccount.Repository
	passed chan struct{}
}

func (s signallingAccounts) UpdateByID(ctx context.Context, id leadaccount.TenantID, fn func(*leadaccount.LeadAccount) (bool, error)) error {
	return s.Repository.UpdateByID(ctx, id, func(a *leadaccount.LeadAccount) (bool, error) {
		close(s.passed)
		return fn(a)
	})
}

type sagaRace struct {
	tx       *pg.Transactor
	accounts *adapters.LeadAccountRepository
	outbox   *adapters.OutboxEnqueuer
	tenant   leadaccount.TenantID
	purchase string
	now      time.Time
}

func newSagaRace(t *testing.T, allowance int) sagaRace {
	t.Helper()
	pool := platformPool(t)
	r := sagaRace{
		tx: pg.NewTransactor(pool), accounts: adapters.NewLeadAccountRepository(pool, pg.NewTransactor(pool)),
		outbox: adapters.NewOutboxEnqueuer(), tenant: leadaccount.TenantID(ids.NewV7().String()),
		purchase: ids.NewV7().String(), now: time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC),
	}
	seedComplimentaryAccount(t, r.accounts, r.tenant, allowance, r.now)
	return r
}

func (r sagaRace) charge(accounts leadaccount.Repository) command.ChargeAccountHandler {
	return command.NewChargeAccountHandler(r.tx, accounts, r.outbox, func() time.Time { return r.now })
}

func (r sagaRace) cmd() command.ChargeAccountCommand {
	return command.ChargeAccountCommand{
		PurchaseID: platformlead.PurchaseID(r.purchase), PlatformLeadID: platformlead.ID(ids.NewV7().String()),
		TenantID: platformlead.TenantID(r.tenant.String()), ListPricePaisa: 50000,
	}
}

// answers counts the ledger entries of the purchase (the ledger is unique on it) and the events queued for it.
func (r sagaRace) answers(t *testing.T) (entries, events int) {
	t.Helper()
	switch _, err := r.accounts.GetEntryByPurchase(t.Context(), r.tenant, r.purchase); {
	case err == nil:
		entries = 1
	case !errors.Is(err, leadaccount.ErrEntryNotFound):
		t.Fatalf("read the ledger: %v", err)
	}
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, platformPool(t)) {
		if bytes.Contains(row.Message.Payload, []byte(r.purchase)) {
			events++
		}
	}
	return entries, events
}

// A Try again that arrives while the original request is still being answered waits for it, then repeats the recorded
// answer: one ledger entry, one unit of the allowance, and the same charged event twice.
func TestChargeAccount_ARetryRacingTheOriginalDeliveryChargesOnce(t *testing.T) {
	t.Parallel()
	r := newSagaRace(t, 5)
	hold := holdingAccounts{Repository: r.accounts, in: make(chan struct{}), holder: make(chan uint32, 1), release: make(chan struct{})}
	firstDone := make(chan error, 1)
	go func() { firstDone <- r.charge(hold).Handle(t.Context(), r.cmd()) }()
	<-hold.in

	passed := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- r.charge(signallingAccounts{Repository: r.accounts, passed: passed}).Handle(t.Context(), r.cmd())
	}()
	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%platform.lead_accounts%FOR UPDATE%", <-hold.holder, passed); err != nil {
		close(hold.release)
		t.Fatalf("the retry must queue behind the original delivery's account lock: %v", err)
	}
	close(hold.release)
	if err := <-firstDone; err != nil {
		t.Fatalf("original delivery: %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatalf("retry: %v", err)
	}

	entries, events := r.answers(t)
	if entries != 1 || events != 2 {
		t.Fatalf("ledger entries %d, charged events %d: want one charge and its answer sent twice", entries, events)
	}
	a, err := r.accounts.GetByTenant(t.Context(), r.tenant)
	if err != nil || a.AllowanceUsed() != 1 {
		t.Fatalf("allowance used = %d (%v), want 1", a.AllowanceUsed(), err)
	}
}

// A charge whose answer cannot be queued rolls back with it: the ledger is unique on the purchase, so a stray entry would
// hide the lost answer and the retry would never send it.
func TestChargeAccount_AFailedOutboxRollsBackTheEntryAndTheAllowance(t *testing.T) {
	t.Parallel()
	r := newSagaRace(t, 3)
	h := command.NewChargeAccountHandler(r.tx, r.accounts, failingOutbox{}, func() time.Time { return r.now })
	if err := h.Handle(t.Context(), r.cmd()); err == nil {
		t.Fatal("charge with a failing outbox answered nil")
	}
	if entries, events := r.answers(t); entries != 0 || events != 0 {
		t.Errorf("ledger entries %d, events %d after the rollback, want none", entries, events)
	}
	a, err := r.accounts.GetByTenant(t.Context(), r.tenant)
	if err != nil || a.AllowanceUsed() != 0 {
		t.Errorf("allowance used = %d (%v), want 0", a.AllowanceUsed(), err)
	}
}

type failingOutbox struct{}

func (failingOutbox) EnqueueInTx(context.Context, ...integrationevents.Event) error {
	return errors.New("outbox down")
}

// Several Try again requests at once charge once: whoever comes second to the lock repeats the recorded answer.
func TestChargeAccount_SeveralRetriesAtOnceChargeOnce(t *testing.T) {
	t.Parallel()
	const n = 6
	r := newSagaRace(t, 5)
	cmd := r.cmd()
	var wg sync.WaitGroup
	errs := make([]error, n)
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = r.charge(r.accounts).Handle(t.Context(), cmd)
		}()
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("retry %d: %v", i, err)
		}
	}
	entries, events := r.answers(t)
	if entries != 1 || events != n {
		t.Fatalf("ledger entries %d, charged events %d: want one charge and %d answers", entries, events, n)
	}
	a, err := r.accounts.GetByTenant(t.Context(), r.tenant)
	if err != nil || a.AllowanceUsed() != 1 {
		t.Fatalf("allowance used = %d (%v), want 1", a.AllowanceUsed(), err)
	}
}

type fixedCompany struct{ ref command.CompanyRef }

func (f fixedCompany) Company(context.Context, leadaccount.TenantID) (command.CompanyRef, error) {
	return f.ref, nil
}

// Staff setting the entitlement of a company whose registration event is being handled at that moment: the registration
// holds the first insert open, staff queue behind it, and when it commits there is one account (the registration's name)
// carrying staff's entitlement.
func TestLeadAccount_StaffCreatingTheAccountWhileTheRegistrationDoesLeavesOne(t *testing.T) {
	t.Parallel()
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	accounts := adapters.NewLeadAccountRepository(pool, tx)
	tenant := leadaccount.TenantID(ids.NewV7().String())
	now := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	register := command.NewInitialiseLeadAccountHandler(accounts, func() time.Time { return now })
	staff := command.NewSetEntitlementHandler(accounts, fixedCompany{command.CompanyRef{Name: "Staff Named Pharma", Slug: "staff-" + tenant.String()[:8]}}, func() time.Time { return now })

	holder, inserted, release := make(chan uint32, 1), make(chan struct{}), make(chan struct{})
	registered := make(chan error, 1)
	go func() {
		registered <- tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
			p, _ := pg.TxFromContext(ctx)
			holder <- p.Conn().PgConn().PID()
			_, err := register.Handle(ctx, command.InitialiseLeadAccountCommand{TenantID: tenant, CompanyName: "Registered Pharma", CompanySlug: "reg-" + tenant.String()[:8]})
			close(inserted)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			return err
		})
	}()
	<-inserted

	allowance := 7
	done := make(chan struct{})
	staffDone := make(chan error, 1)
	go func() {
		staffDone <- staff.Handle(t.Context(), command.SetEntitlementCommand{
			TenantID: tenant, Mode: leadaccount.ModeComplimentary, AllowanceTotal: &allowance, ByPerson: uuid.NewString(), Reason: "pilot",
		})
		close(done)
	}()
	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%platform.lead_accounts%", <-holder, done); err != nil {
		close(release)
		t.Fatalf("staff's insert must queue behind the registration's: %v", err)
	}
	close(release)
	if err := <-registered; err != nil {
		t.Fatalf("registration: %v", err)
	}
	if err := <-staffDone; err != nil {
		t.Fatalf("staff: %v", err)
	}

	a, err := accounts.GetByTenant(t.Context(), tenant)
	if err != nil {
		t.Fatalf("account: %v", err)
	}
	if a.CompanyName() != "Registered Pharma" {
		t.Errorf("company name = %q, want the registration's (it created the one account)", a.CompanyName())
	}
	if e := a.Entitlement(); e.Mode != leadaccount.ModeComplimentary || e.AllowanceTotal == nil || *e.AllowanceTotal != allowance {
		t.Errorf("entitlement = %+v, want staff's complimentary allowance of %d kept", e, allowance)
	}
	if err := accounts.Add(t.Context(), a); !errors.Is(err, leadaccount.ErrExists) {
		t.Errorf("a second add = %v, want ErrExists: one account", err)
	}
}
