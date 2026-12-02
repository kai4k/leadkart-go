package subscribers_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	companysettingsevents "github.com/leadkart/leadkart-go/internal/companysettings/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/ports/subscribers"
)

type tenantUoW struct{}

func (tenantUoW) WithinTenantTx(ctx context.Context, _ string, fn func(context.Context) error) error {
	return fn(ctx)
}

type recordingStore struct {
	stored map[tenant.ID]commercepolicy.Versioned
}

func (s *recordingStore) StoreIfNewer(_ context.Context, id tenant.ID, p commercepolicy.Versioned) (bool, error) {
	if cur, ok := s.stored[id]; ok && cur.Version >= p.Version {
		return false, nil
	}
	s.stored[id] = p
	return true, nil
}

func silentLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

var at = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

// GOR-I4: Purchase keeps its own replica of the company policy; a change stores the whole policy, a
// replay or an older version changes nothing, and a malformed policy is an error, never stored.
func TestPolicyChangedSubscriber_AppliesTheWholePolicyAndReplayIsHarmless(t *testing.T) {
	t.Parallel()
	store := &recordingStore{stored: map[tenant.ID]commercepolicy.Versioned{}}
	sub := subscribers.NewPolicyChangedSubscriber(command.NewApplyPolicyHandler(tenantUoW{}, store), silentLog())
	tid := uuid.New()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	pol := commercepolicy.Default()
	pol.Purchase.RateToleranceBps = 500
	evt := &companysettingsevents.PolicyChangedV1{TenantIDClaim: tid, Version: 5, Policy: pol, OccurredAtUTC: at}
	for range 3 {
		require.NoError(t, sub.Handle(ctx, evt))
	}
	got := store.stored[tenant.ID(tid.String())]
	require.Equal(t, int64(5), got.Version)
	require.Equal(t, 500, got.Policy.Purchase.RateToleranceBps)

	older := &companysettingsevents.PolicyChangedV1{TenantIDClaim: tid, Version: 4, Policy: commercepolicy.Default(), OccurredAtUTC: at}
	require.NoError(t, sub.Handle(ctx, older))
	require.Equal(t, int64(5), store.stored[tenant.ID(tid.String())].Version)

	malformed := &companysettingsevents.PolicyChangedV1{TenantIDClaim: tid, Version: 9, OccurredAtUTC: at}
	require.Error(t, sub.Handle(ctx, malformed))

	republished := &companysettingsevents.PolicyRepublishedV1{TenantIDClaim: tid, Version: 6, Policy: pol, OccurredAtUTC: at}
	require.NoError(t, sub.HandleRepublished(ctx, republished))
	require.Equal(t, int64(6), store.stored[tenant.ID(tid.String())].Version)
}

// The envelope's tenant decides; a payload naming another tenant is a permanent refusal and nothing is
// stored under either.
func TestPolicyChangedSubscriber_RefusesAPayloadThatNamesAnotherTenant(t *testing.T) {
	t.Parallel()
	store := &recordingStore{stored: map[tenant.ID]commercepolicy.Versioned{}}
	sub := subscribers.NewPolicyChangedSubscriber(command.NewApplyPolicyHandler(tenantUoW{}, store), silentLog())
	envelope, payload := uuid.New(), uuid.New()
	evt := &companysettingsevents.PolicyChangedV1{TenantIDClaim: payload, Version: 1, Policy: commercepolicy.Default(), OccurredAtUTC: at}
	err := sub.Handle(tenancy.WithID(t.Context(), tenancy.ID(envelope.String())), evt)
	require.Error(t, err)
	require.True(t, messaging.IsNonRetryable(err))
	require.Empty(t, store.stored)
	require.Error(t, sub.Handle(t.Context(), evt), "no envelope tenant")
}

// Both handlers are registered under their stable names and opt in to replay (newer version only).
func TestHandlers_ThePolicyReplicaIsRegisteredAndReplaySafe(t *testing.T) {
	t.Parallel()
	hs := subscribers.Handlers(&subscribers.PolicyChangedSubscriber{})
	require.Len(t, hs, 2)
	require.Equal(t, "purchase.subscribers.PolicyChanged", hs[0].HandlerName())
	require.Equal(t, "purchase.subscribers.PolicyRepublished", hs[1].HandlerName())
	require.ElementsMatch(t, []string{subscribers.HandlerPolicyChanged, subscribers.HandlerPolicyRepublished}, messaging.ReplaySafeHandlerNames(hs))
	require.Empty(t, subscribers.Handlers(nil))
}
