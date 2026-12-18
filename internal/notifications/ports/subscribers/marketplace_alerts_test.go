package subscribers_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
	platformevents "github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

type fixedMarketplaceRecipients struct{ people []membership.ID }

func (f fixedMarketplaceRecipients) MarketplaceAlertRecipients(context.Context, tenant.ID) ([]membership.ID, error) {
	return f.people, nil
}

var _ command.MarketplaceAlertRecipientResolver = fixedMarketplaceRecipients{}

func newMarketplaceSub(repo *notificationtest.FakeRepository, people ...membership.ID) *subscribers.MarketplaceAlertSubscriber {
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	return subscribers.NewMarketplaceAlertSubscriber(create, fixedMarketplaceRecipients{people: people}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func charged(tid uuid.UUID, total, left int, dailyCap bool) *platformevents.LeadPurchaseChargedV1 {
	return &platformevents.LeadPurchaseChargedV1{
		PurchaseID: uuid.NewString(), TenantIDClaim: tid, PlatformLeadID: uuid.NewString(), PricingMode: "complimentary",
		AllowanceTotal: &total, AllowanceLeft: &left, DailyCapReached: dailyCap, OccurredAtUTC: alertNow,
	}
}

func marketplaceNotices(t *testing.T, repo *notificationtest.FakeRepository, tid uuid.UUID, m membership.ID) []*notification.Notification {
	t.Helper()
	var out []*notification.Notification
	for _, n := range inbox(t, repo, tid, m) {
		if n.Category() == notification.CategoryMarketplaceAllowance {
			out = append(out, n)
		}
	}
	return out
}

// The buyers are told once, when the free allowance reaches a fifth of its total (rounded up): 10 free leads warn at 2 left, 3 at 1;
// the purchases before it and after it say nothing, and a redelivery of the one that warned writes nothing more.
func TestAllowanceAlert_FiresAtTwentyPercentOnce(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	buyer := membership.ID(ids.NewV7().String())
	sub := newMarketplaceSub(repo, buyer)

	for _, left := range []int{9, 5, 3} {
		require.NoError(t, sub.Handle(t.Context(), charged(tid, 10, left, false)))
	}
	require.Empty(t, marketplaceNotices(t, repo, tid, buyer), "more than a fifth left: nothing to say")

	warn := charged(tid, 10, 2, false)
	require.NoError(t, sub.Handle(t.Context(), warn))
	require.NoError(t, sub.Handle(t.Context(), warn), "a redelivery")
	got := marketplaceNotices(t, repo, tid, buyer)
	require.Len(t, got, 1)
	target, ok := got[0].Target()
	require.True(t, ok)
	require.Equal(t, notification.TargetMarketplace, target.Kind)
	require.Contains(t, got[0].Body(), "2 of 10")

	require.NoError(t, sub.Handle(t.Context(), charged(tid, 10, 1, false)))
	require.Len(t, marketplaceNotices(t, repo, tid, buyer), 1, "below the line again: said already")

	// a small allowance: 3 free leads, a fifth rounded up is 1
	other := uuid.New()
	small := newMarketplaceSub(repo, buyer)
	require.NoError(t, small.Handle(t.Context(), charged(other, 3, 2, false)))
	require.Empty(t, marketplaceNotices(t, repo, other, buyer))
	require.NoError(t, small.Handle(t.Context(), charged(other, 3, 1, false)))
	require.Len(t, marketplaceNotices(t, repo, other, buyer), 1)
}

// The last free lead says the allowance is used up, and that is a notice of its own.
func TestAllowanceAlert_FiresAtZero(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	buyer := membership.ID(ids.NewV7().String())
	sub := newMarketplaceSub(repo, buyer)

	require.NoError(t, sub.Handle(t.Context(), charged(tid, 10, 2, false)))
	require.NoError(t, sub.Handle(t.Context(), charged(tid, 10, 0, false)))
	require.NoError(t, sub.Handle(t.Context(), charged(tid, 10, 0, false)))
	got := marketplaceNotices(t, repo, tid, buyer)
	require.Len(t, got, 2, "one at a fifth, one at none")
	titles := []string{got[0].Title(), got[1].Title()}
	require.Contains(t, titles, "Your free lead allowance is used up")
}

// Reaching the day's cap tells the buyers; an unlimited allowance and a purchase repeated from the ledger (no figures) say nothing.
func TestAllowanceAlert_DailyCap(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	buyer := membership.ID(ids.NewV7().String())
	sub := newMarketplaceSub(repo, buyer)

	require.NoError(t, sub.Handle(t.Context(), charged(tid, 100, 60, false)))
	require.Empty(t, marketplaceNotices(t, repo, tid, buyer))
	require.NoError(t, sub.Handle(t.Context(), charged(tid, 100, 59, true)))
	got := marketplaceNotices(t, repo, tid, buyer)
	require.Len(t, got, 1)
	require.Equal(t, "You have reached today's lead limit", got[0].Title())

	unlimited := &platformevents.LeadPurchaseChargedV1{PurchaseID: uuid.NewString(), TenantIDClaim: tid, PlatformLeadID: uuid.NewString(), PricingMode: "paid", OccurredAtUTC: alertNow}
	require.NoError(t, sub.Handle(t.Context(), unlimited))
	require.Len(t, marketplaceNotices(t, repo, tid, buyer), 1, "no figures, nothing to say")
}

// Every recipient the resolver names is told; none named is a warning, not an error.
func TestAllowanceAlert_EveryRecipientIsTold(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	a, b := membership.ID(ids.NewV7().String()), membership.ID(ids.NewV7().String())
	require.NoError(t, newMarketplaceSub(repo, a, b).Handle(t.Context(), charged(tid, 10, 0, false)))
	require.Len(t, marketplaceNotices(t, repo, tid, a), 1)
	require.Len(t, marketplaceNotices(t, repo, tid, b), 1)
	require.NoError(t, newMarketplaceSub(repo).Handle(t.Context(), charged(uuid.New(), 10, 0, false)))
}
