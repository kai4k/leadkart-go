package query_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// A dispatching note reads stalled once its request is as old as the bound (the one rule, [messaging.SagaStalled]),
// by the injected clock; the flag is derived on every read and no other status is ever stalled.
func TestGetConsignmentNote_StalledIsDerivedWithTheInjectedClock(t *testing.T) {
	t.Parallel()
	const after = messaging.SagaStallAfter
	asked := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	tid := tenant.ID(ids.NewV7().String())
	repo := consignmentnotetest.NewFakeRepository()
	cn, err := consignmentnote.New(consignmentnote.NewInput{
		ID: consignmentnote.ID(ids.NewV7().String()), TenantID: tid, OrderID: consignmentnote.OrderID(ids.NewV7().String()),
		CustomerLeadID: consignmentnote.LeadID(ids.NewV7().String()), CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 1,
		CreatedByMembershipID: membership.ID(ids.NewV7().String()), Now: asked.Add(-time.Hour),
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), cn))
	read := func(now time.Time) query.ConsignmentNoteView {
		t.Helper()
		got, err := query.NewGetConsignmentNoteHandler(repo, query.WithStall(func() time.Time { return now }, messaging.SagaStalled)).
			Handle(t.Context(), query.GetConsignmentNoteQuery{TenantID: tid, ConsignmentNoteID: cn.ID()})
		require.NoError(t, err)
		return *got
	}

	require.False(t, read(asked).Stalled, "pending is never stalled")
	require.NoError(t, cn.RequestDispatch(ids.NewV7().String(), "BDX-1", membership.ID(ids.NewV7().String()), asked))

	fresh := read(asked.Add(after - time.Second))
	require.Equal(t, "dispatching", fresh.Status)
	require.False(t, fresh.Stalled)
	require.NotNil(t, fresh.DispatchRequestedAt)
	require.True(t, read(asked.Add(after)).Stalled, "the bound counts in, as for every saga record")
}

// WithStall refuses a missing clock or rule at wiring time, as NewRequestDispatchHandler does: a nil
// rule would leave every note silently unstalled.
func TestWithStall_RefusesANilClockOrRule(t *testing.T) {
	t.Parallel()
	now := func() time.Time { return time.Time{} }
	require.Panics(t, func() { query.WithStall(now, nil) })
	require.Panics(t, func() { query.WithStall(nil, messaging.SagaStalled) })
}
