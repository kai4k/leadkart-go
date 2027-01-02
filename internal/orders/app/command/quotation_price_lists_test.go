package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/pricelist"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

type ratesInForce struct {
	rates pricelist.InForce
	on    *time.Time
}

func (r ratesInForce) RatesInForce(_ context.Context, _ tenancy.ID, _ string, _ []string, on time.Time) (pricelist.InForce, error) {
	*r.on = on
	return r.rates, nil
}

func TestCreateQuotation_PricesFromThePriceListInForce(t *testing.T) {
	t.Parallel()
	ctx, tid, lead := t.Context(), tenancy.ID(uuid.NewString()), uuid.NewString()
	listed, unlisted := uuid.NewString(), uuid.NewString()
	var on time.Time
	lists := ratesInForce{on: &on, rates: pricelist.InForce{
		Tier:  pricelist.TierPTS,
		Rates: map[string]pricelist.Rate{listed: {ListID: "pl1", RatePaise: 7000}},
	}}
	quotes := quotationtest.NewFakeRepository()
	create := command.NewCreateQuotationHandler(fakeUoW{}, quotes, documentnumbertest.NewFakeAllocator(), quotationtest.NewFakeCatalog(),
		quotationtest.Policy{}, quotationtest.SupplyStates{}, std30(), now, qID).
		WithPriceLists(lists)

	id, err := create.Handle(ctx, command.CreateQuotationCommand{
		TenantID: tid, CustomerLeadID: lead, CreatedByMembershipID: "m",
		Items: []command.QuotationLine{{ProductID: listed, Quantity: 2}, {ProductID: unlisted, Quantity: 1}},
	})
	require.NoError(t, err)
	q, err := quotes.GetByID(ctx, tid, id)
	require.NoError(t, err)
	items := q.CurrentRevision().Items

	require.Equal(t, int64(7000), items[0].ListRatePaise)
	require.Equal(t, int64(7000), items[0].UnitSalePaise)
	require.Equal(t, "pl1", items[0].PriceSource)
	require.False(t, items[0].PTSRateMissing)
	// a PTS customer with no PTS rate gets the product's rate, flagged
	require.Equal(t, int64(9000), items[1].ListRatePaise)
	require.Equal(t, quotation.PriceFromProduct, items[1].PriceSource)
	require.True(t, items[1].PTSRateMissing)
	require.False(t, on.IsZero())
}
