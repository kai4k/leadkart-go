package query_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// fakePriceReader answers fixed rows and records what it was asked.
type fakePriceReader struct {
	rows        []query.ProductPrice
	err         error
	calls       int
	ids         []string
	minSellable time.Time
}

func (f *fakePriceReader) ProductPrices(_ context.Context, _ tenant.ID, ids []string, minSellable time.Time) ([]query.ProductPrice, error) {
	f.calls++
	f.ids, f.minSellable = ids, minSellable
	return f.rows, f.err
}

var pricesNow = time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)

// TestProductPricesHandler: one read per quote, keyed by product, bounded by the company's own
// expiry rule (the bound FEFO allocation applies), an unknown product absent; no read for no products,
// and a quote of too many products is refused before any read.
func TestProductPricesHandler(t *testing.T) {
	t.Parallel()
	tid := tenant.ID("0197a2c0-0000-7000-8000-000000000001")
	t.Run("one read, keyed by product, bounded by the sellable window", func(t *testing.T) {
		t.Parallel()
		r := &fakePriceReader{rows: []query.ProductPrice{{ProductID: "p1", MrpPaise: 9000, DefaultSaleRatePaise: 9500, Active: true}}}
		got, err := query.NewProductPricesHandler(r, policytest.Default(), clockAt(pricesNow)).Handle(t.Context(), query.ProductPricesQuery{TenantID: tid, ProductIDs: []string{"p1", "p2"}})
		require.NoError(t, err)
		require.Equal(t, 1, r.calls)
		require.Equal(t, []string{"p1", "p2"}, r.ids)
		want := batch.SaleWindowFrom(commercepolicy.Default(), pricesNow)
		require.Equal(t, want.MinSellable, r.minSellable, "the one expiry bound FEFO allocates under")
		require.Equal(t, int64(9000), got["p1"].MrpPaise)
		require.NotContains(t, got, "p2", "a product the company does not have is absent")
	})
	t.Run("no products, no read", func(t *testing.T) {
		t.Parallel()
		r := &fakePriceReader{}
		got, err := query.NewProductPricesHandler(r, policytest.Default(), clockAt(pricesNow)).Handle(t.Context(), query.ProductPricesQuery{TenantID: tid})
		require.NoError(t, err)
		require.Empty(t, got)
		require.Zero(t, r.calls)
	})
	t.Run("too many products are refused before any read", func(t *testing.T) {
		t.Parallel()
		r := &fakePriceReader{}
		_, err := query.NewProductPricesHandler(r, policytest.Default(), clockAt(pricesNow)).Handle(t.Context(), query.ProductPricesQuery{
			TenantID: tid, ProductIDs: make([]string, query.MaxPricedProducts+1),
		})
		require.Error(t, err)
		require.Zero(t, r.calls)
	})
	t.Run("a tenant is required; a read error is returned", func(t *testing.T) {
		t.Parallel()
		_, err := query.NewProductPricesHandler(&fakePriceReader{}, policytest.Default(), clockAt(pricesNow)).Handle(t.Context(), query.ProductPricesQuery{ProductIDs: []string{"p1"}})
		require.Error(t, err)
		boom := errors.New("boom")
		_, err = query.NewProductPricesHandler(&fakePriceReader{err: boom}, policytest.Default(), clockAt(pricesNow)).Handle(t.Context(), query.ProductPricesQuery{TenantID: tid, ProductIDs: []string{"p1"}})
		require.ErrorIs(t, err, boom)
	})
}
