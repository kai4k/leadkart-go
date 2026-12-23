//go:build integration

// arch-test:no-timeout-needed — per-test clone database + pgxpool conn timeouts + package-level
//   `task ci:test:int -timeout=15m` already bound execution.

package adapters_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// A purchase the account has answered, charged or declined, takes nothing more from the allowance or the day, though the lead has not
// recorded the answer yet; only an unanswered one is pending.
func TestAccountCapacity_PendingIsOnlyThePurchasesTheAccountHasNotAnswered(t *testing.T) {
	t.Parallel()
	f := newBrowseFixture(t)
	pool := platformPool(t)
	accounts := adapters.NewLeadAccountRepository(pool, f.tx)
	tenant, member := newTenant(), unverifiedcontact.MembershipID(ids.NewV7().String())
	now := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	seedComplimentaryAccount(t, accounts, leadaccount.TenantID(tenant), 1, now)

	request := func() string {
		t.Helper()
		lead, _ := f.seed(seedSpec{})
		id := ids.NewV7().String()
		if err := f.leads.UpdateByID(t.Context(), lead, func(l *platformlead.PlatformLead) (bool, error) {
			return true, l.RequestPurchase(platformlead.PurchaseID(id), tenant, member, now)
		}); err != nil {
			t.Fatalf("request: %v", err)
		}
		return id
	}
	answer := func(purchase string) {
		t.Helper()
		if err := accounts.UpdateByID(t.Context(), leadaccount.TenantID(tenant), func(a *leadaccount.LeadAccount) (bool, error) {
			_, err := a.Answer(purchase, 50000, now)
			return true, err
		}); err != nil {
			t.Fatalf("answer: %v", err)
		}
	}
	answer(request()) // charged: the allowance's one
	answer(request()) // declined: nothing left
	request()         // not answered yet

	capacity := adapters.NewAccountCapacity(query.NewGetLeadAccountHandler(accounts, func() time.Time { return now }), pool, f.tx)
	room, err := capacity.Capacity(t.Context(), tenant)
	if err != nil {
		t.Fatalf("capacity: %v", err)
	}
	if room.Pending != 1 {
		t.Fatalf("pending = %d, want 1: the charged and the declined purchase are answered", room.Pending)
	}
}
