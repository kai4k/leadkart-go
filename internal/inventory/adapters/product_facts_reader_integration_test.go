//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; two short seeded reads.
// arch-test:parallel-safe — fresh tenant ids, RLS isolation.

package adapters_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// A company's read of product names and facts answers its own products and never another company's, even
// when asked for that company's ids.
func TestProductNamesReader_UnderRLS(t *testing.T) {
	t.Parallel()
	mine, theirs := newStockRig(t), newStockRig(t)
	own := mine.product(t, product.Spec{DosageForm: "Tablet"})
	foreign := theirs.product(t, product.Spec{DosageForm: "Tablet"})
	reader := adapters.NewProductFactsReader(repoFixture(t), pg.NewTransactor(repoFixture(t)))

	names, err := reader.ProductNames(mine.ctx, mine.tid, []string{own.String(), foreign.String(), "not-a-uuid"})
	require.NoError(t, err)
	require.Len(t, names, 1)
	require.Equal(t, own.String(), names[0].ProductID)
	require.Equal(t, "Stock Drug", names[0].Name)
	require.True(t, names[0].Active)

	facts, err := reader.ProductFacts(mine.ctx, mine.tid, []string{own.String(), foreign.String()})
	require.NoError(t, err)
	require.Len(t, facts, 1)
	require.Equal(t, "3004", facts[0].HSN)
	require.True(t, facts[0].GSTRateSet)
	require.EqualValues(t, 500, facts[0].GSTRateBps)
}
