package subscribers_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
	"github.com/leadkart/leadkart-go/internal/platform/ports/subscribers"
)

func newSagaSubscriber() *subscribers.PurchaseSagaSubscriber {
	leads := platformtest.NewFakePlatformLeadRepository()
	accounts := platformtest.NewFakeLeadAccountRepository()
	outbox := platformtest.NewFakeOutbox()
	uow := platformtest.NewFakeUnitOfWork(accounts, leads)
	now := func() time.Time { return testNow }
	return subscribers.NewPurchaseSagaSubscriber(
		command.NewChargeAccountHandler(uow, accounts, outbox, now),
		command.NewConfirmPurchaseHandler(uow, leads, outbox, now),
		command.NewFailPurchaseHandler(leads, now))
}

// Ruling 9: a handler is ReplaySafe only where a late delivery cannot leave wrong state. The two that apply the account's
// final answer to the purchase are; the one that moves the allowance is not.
func TestPurchaseSagaHandlers_OnlyTheTwoSettlingStepsAreReplaySafe(t *testing.T) {
	t.Parallel()
	hs := newSagaSubscriber().Handlers()
	if len(hs) != 3 {
		t.Fatalf("%d handlers, want the three saga steps", len(hs))
	}
	got := messaging.ReplaySafeHandlerNames(hs)
	want := map[string]bool{subscribers.HandlerConfirmPurchaseOnCharged: true, subscribers.HandlerFailPurchaseOnDeclined: true}
	if len(got) != len(want) {
		t.Fatalf("replay-safe = %v, want exactly %v", got, want)
	}
	for _, n := range got {
		if !want[n] {
			t.Errorf("%s is replay-safe, want only the two settling steps", n)
		}
	}
}

// An answer that names a purchase the lead does not hold, or a lead that does not exist, no retry can mend: it
// dead-letters at once and stays visible (ruling 8).
func TestPurchaseSaga_AnAnswerNoRetryCanMendDeadLettersAtOnce(t *testing.T) {
	t.Parallel()
	s := newSagaSubscriber()
	tenant := uuid.New()
	missing := integrationevents.LeadPurchaseChargedV1{
		PurchaseID: ids.NewV7().String(), TenantIDClaim: tenant, PlatformLeadID: ids.NewV7().String(), PricingMode: "complimentary", OccurredAtUTC: testNow,
	}
	if err := s.HandleCharged(t.Context(), &missing); !messaging.IsNonRetryable(err) {
		t.Errorf("charged answer for an unknown lead = %v, want a non-retryable error", err)
	}
	declined := integrationevents.LeadPurchaseDeclinedV1{
		PurchaseID: ids.NewV7().String(), TenantIDClaim: tenant, PlatformLeadID: ids.NewV7().String(), Code: "allowance_exhausted", OccurredAtUTC: testNow,
	}
	if err := s.HandleDeclined(t.Context(), &declined); !messaging.IsNonRetryable(err) {
		t.Errorf("declined answer for an unknown lead = %v, want a non-retryable error", err)
	}
}
