package subscribers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	"github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
)

type recordingRecomputer struct {
	cmds []command.RecomputeStockFactsCommand
}

func (r *recordingRecomputer) Handle(_ context.Context, cmd command.RecomputeStockFactsCommand) error {
	r.cmds = append(r.cmds, cmd)
	return nil
}

func TestStockFactsSubscriber_RecomputesWhatEachEventNames(t *testing.T) {
	t.Parallel()
	tid, pid, bid := uuid.New(), uuid.New(), uuid.New()
	productOnly := []product.ID{product.ID(pid.String())}
	cases := []struct {
		name     string
		deliver  func(context.Context, *subscribers.StockFactsSubscriber) error
		products []product.ID
		batches  []batch.ID
	}{
		{"products registered", func(ctx context.Context, s *subscribers.StockFactsSubscriber) error {
			return s.HandleProductsRegistered(ctx, &inventoryevents.ProductsRegisteredV1{TenantIDClaim: tid, Items: []inventoryevents.ProductRegisteredItem{{ProductID: pid}}})
		}, productOnly, nil},
		{"products imported", func(ctx context.Context, s *subscribers.StockFactsSubscriber) error {
			return s.HandleProductsImported(ctx, &inventoryevents.ProductsImportedV1{TenantIDClaim: tid, ProductIDs: []uuid.UUID{pid}})
		}, productOnly, nil},
		{"batches registered", func(ctx context.Context, s *subscribers.StockFactsSubscriber) error {
			return s.HandleBatchesRegistered(ctx, &inventoryevents.BatchesRegisteredV1{TenantIDClaim: tid, Items: []inventoryevents.BatchRegisteredItem{{BatchID: bid, ProductID: pid}}})
		}, productOnly, nil},
		{"batches imported", func(ctx context.Context, s *subscribers.StockFactsSubscriber) error {
			return s.HandleBatchesImported(ctx, &inventoryevents.BatchesImportedV1{TenantIDClaim: tid, BatchIDs: []uuid.UUID{bid}})
		}, nil, []batch.ID{batch.ID(bid.String())}},
		{"batch filled", func(ctx context.Context, s *subscribers.StockFactsSubscriber) error {
			return s.HandleBatchFilled(ctx, &inventoryevents.BatchFilledV1{TenantIDClaim: tid, ProductID: pid})
		}, productOnly, nil},
		{"movement logged", func(ctx context.Context, s *subscribers.StockFactsSubscriber) error {
			return s.HandleMovementLogged(ctx, &inventoryevents.StockMovementLoggedV1{TenantIDClaim: tid, ProductID: pid})
		}, productOnly, nil},
		{"product deactivated", func(ctx context.Context, s *subscribers.StockFactsSubscriber) error {
			return s.HandleProductDeactivated(ctx, &inventoryevents.ProductDeactivatedV1{TenantIDClaim: tid, ProductID: pid})
		}, productOnly, nil},
		{"product reactivated", func(ctx context.Context, s *subscribers.StockFactsSubscriber) error {
			return s.HandleProductReactivated(ctx, &inventoryevents.ProductReactivatedV1{TenantIDClaim: tid, ProductID: pid})
		}, productOnly, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := &recordingRecomputer{}
			sub := subscribers.NewStockFactsSubscriber(rec)

			require.NoError(t, tc.deliver(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), sub))

			require.Len(t, rec.cmds, 1)
			require.Equal(t, tid.String(), rec.cmds[0].TenantID.String())
			require.Equal(t, tc.products, rec.cmds[0].ProductIDs)
			require.Equal(t, tc.batches, rec.cmds[0].BatchIDs)

			require.Error(t, tc.deliver(tenancy.WithID(t.Context(), tenancy.ID(uuid.NewString())), sub), "another tenant's envelope")
			require.Len(t, rec.cmds, 1)
		})
	}
}

func TestStockFactsHandlers_AreEightAndReplaySafe(t *testing.T) {
	t.Parallel()
	require.Empty(t, subscribers.StockFactsHandlers(nil))
	hs := subscribers.StockFactsHandlers(subscribers.NewStockFactsSubscriber(&recordingRecomputer{}))
	require.Len(t, hs, 8)
	require.Len(t, messaging.ReplaySafeHandlerNames(hs), 8)
}
