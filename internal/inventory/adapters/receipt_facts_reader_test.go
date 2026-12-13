package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch/batchtest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product/producttest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/receiving"
)

func TestReceiptFactsReader_AnswersTheFactsOfEveryLineInOrder(t *testing.T) {
	t.Parallel()
	products, batches := producttest.NewFakeRepository(), batchtest.NewFakeRepository()
	tid, actor := tenant.ID(ids.NewV7().String()), membership.ID(ids.NewV7().String())
	now := time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)
	p, err := product.New(product.ID(ids.NewV7().String()), tid, actor, product.Spec{SKU: "RF-1", Name: "Drug", DosageForm: "Tablet",
		PackSize: "10", HSNCode: "3004", GSTRateBps: 500, Manufacturer: "Cipla Ltd"}, now)
	require.NoError(t, err)
	require.NoError(t, products.Add(t.Context(), p))
	expiry := time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC)
	b, err := batch.New(batch.ID(ids.NewV7().String()), p.ID(), tid, actor, batch.Spec{BatchNumber: "LOT-1", ManufactureDate: now.AddDate(-1, 0, 0),
		ExpiryDate: expiry, ManufacturerName: "Cipla", ManufacturingLicenceNumber: "ML-1", MRPPaise: 9900, PurchasePricePaise: 5000}, now)
	require.NoError(t, err)
	require.NoError(t, batches.Add(t.Context(), b))
	uow := &tenantTxCounter{}
	reader := adapters.NewReceiptFactsReader(uow, products, batches)

	got, err := reader.ReceiptFacts(t.Context(), tid, []receiving.ReceiptLine{
		{LineNo: 1, ProductID: p.ID(), BatchNumber: "LOT-1"},
		{LineNo: 2, ProductID: p.ID(), BatchNumber: "LOT-NEW"},
		{LineNo: 3, ProductID: product.ID(ids.NewV7().String()), BatchNumber: "LOT-1"},
	})

	require.NoError(t, err)
	require.Equal(t, []receiving.LineFacts{
		{ProductFound: true, ProductActive: true, ProductManufacturer: "Cipla Ltd", Batch: &receiving.ExistingBatch{ExpiryDate: expiry, MRPPaise: 9900, HasMRP: true}},
		{ProductFound: true, ProductActive: true, ProductManufacturer: "Cipla Ltd"},
		{},
	}, got)
	require.Equal(t, 1, uow.opened, "one read transaction for the whole receipt")
}

// tenantTxCounter runs the closure inline and counts the transactions it would open.
type tenantTxCounter struct{ opened int }

func (u *tenantTxCounter) WithinTenantTx(ctx context.Context, _ string, fn func(context.Context) error) error {
	u.opened++
	return fn(ctx)
}
