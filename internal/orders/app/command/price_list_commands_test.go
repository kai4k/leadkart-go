package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/pricelist"
	"github.com/leadkart/leadkart-go/internal/orders/domain/pricelist/pricelisttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

type skuBook map[string]string

func (b skuBook) ProductIDsBySKU(_ context.Context, _ tenancy.ID, skus []string) (map[string]string, error) {
	out := map[string]string{}
	for _, s := range skus {
		if id, ok := b[s]; ok {
			out[s] = id
		}
	}
	return out, nil
}

func newPriceListID() pricelist.ID { return pricelist.ID(uuid.NewString()) }

func TestPriceListCommands(t *testing.T) {
	t.Parallel()
	ctx, tid := t.Context(), tenancy.ID(uuid.NewString())
	bySKU, byID := uuid.NewString(), uuid.NewString()
	catalog := quotationtest.NewFakeCatalog()
	catalog.Strict = true
	catalog.Prices[bySKU] = quotation.CatalogPrice{ProductID: bySKU, SKU: "A1", Name: "Amox"}
	catalog.Prices[byID] = quotation.CatalogPrice{ProductID: byID, SKU: "B1", Name: "Bcom"}
	repo := pricelisttest.NewFakeRepository()
	create := command.NewCreatePriceListHandler(repo, now, newPriceListID)
	set := command.NewSetPriceListItemsHandler(repo, catalog, skuBook{"A1": bySKU}, quotationtest.Policy{}, now)
	terms := pricelist.Terms{Name: "PTR", Tier: pricelist.TierPTR, ValidFrom: now().Add(30 * 24 * time.Hour)}

	id, err := create.Handle(ctx, command.CreatePriceListCommand{TenantID: tid, Terms: terms, By: "m"})
	require.NoError(t, err)

	// one bad row stops the whole write, and every bad row is named
	err = set.Handle(ctx, command.SetPriceListItemsCommand{
		TenantID: tid, ID: id, ExpectedVersion: 1, By: "m",
		Items: []command.PriceListItemInput{
			{SKU: "A1", RatePaise: 100}, {SKU: "NOPE", RatePaise: 1}, {ProductID: bySKU, RatePaise: 2},
			{ProductID: uuid.NewString(), RatePaise: 3}, {ProductID: byID, RatePaise: -1},
		},
	})
	var rows command.PriceListRowsError
	require.ErrorAs(t, err, &rows)
	require.Equal(t, []int{1, 2, 3, 4}, []int{rows[0].Row, rows[1].Row, rows[2].Row, rows[3].Row})
	items, err := repo.ListItems(ctx, tid, id)
	require.NoError(t, err)
	require.Empty(t, items)

	require.NoError(t, set.Handle(ctx, command.SetPriceListItemsCommand{
		TenantID: tid, ID: id, ExpectedVersion: 1, By: "m",
		Items: []command.PriceListItemInput{{SKU: "A1", RatePaise: 100}, {ProductID: byID, RatePaise: 200}},
	}))

	// a copy starts as a draft with the source's rates
	copied, err := create.Handle(ctx, command.CreatePriceListCommand{TenantID: tid, Terms: terms, CopyFrom: id, By: "m"})
	require.NoError(t, err)
	items, err = repo.ListItems(ctx, tid, copied)
	require.NoError(t, err)
	require.Equal(t, []pricelist.Item{
		{ProductID: bySKU, SKU: "A1", ProductName: "Amox", RatePaise: 100},
		{ProductID: byID, SKU: "B1", ProductName: "Bcom", RatePaise: 200},
	}, items)

	turn := command.NewSetPriceListActiveHandler(repo, quotationtest.Policy{}, now)
	require.NoError(t, turn.Handle(ctx, command.SetPriceListActiveCommand{TenantID: tid, ID: id, Active: true, ExpectedVersion: 2, By: "m"}))
	require.Equal(t, pricelist.StatusActive, repo.Rows[id].Status())
	require.NoError(t, turn.Handle(ctx, command.SetPriceListActiveCommand{TenantID: tid, ID: id, ExpectedVersion: 3, By: "m"}))
	require.Equal(t, pricelist.StatusDraft, repo.Rows[id].Status())

	name := "PTR June"
	update := command.NewUpdatePriceListHandler(repo, quotationtest.Policy{}, now)
	require.NoError(t, update.Handle(ctx, command.UpdatePriceListCommand{
		TenantID: tid, ID: id, Change: pricelist.Change{Name: &name}, ExpectedVersion: 4, By: "m",
	}))
	require.Equal(t, name, repo.Rows[id].Terms().Name)
}
