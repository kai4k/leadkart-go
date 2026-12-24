package ports

import (
	"context"
	"log/slog"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// What a member types into a medicine or batch filter is free text, so the export audit keeps only that it was set.
func TestInventoryExports_AuditKeepsNoTypedText(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.DiscardHandler)
	products, batches := productsExport(log, app.Application{}), batchesExport(log, app.Application{})
	asked := func(keys ...string) url.Values {
		q := url.Values{}
		for _, key := range keys {
			q.Set(key, "9876543210")
		}
		return q
	}
	medicines := asked("search", "category", "dosage_form", "manufacturer")
	register := asked("q", "maker")

	for name, kept := range map[string]map[string]string{
		"medicines": tablehttp.AuditParams(medicines, products.Spec, products.TextParams),
		"batches":   tablehttp.AuditParams(register, batches.Spec, batches.TextParams),
	} {
		require.NotEmpty(t, kept, name)
		for key, value := range kept {
			require.Equal(t, "set", value, "%s %s", name, key)
		}
	}
	require.Len(t, tablehttp.AuditParams(medicines, products.Spec, products.TextParams), len(medicines))
	require.Len(t, tablehttp.AuditParams(register, batches.Spec, batches.TextParams), len(register))
}

// paidRegister answers the batch register with one batch the company paid 18000 paise for.
type paidRegister struct{ b *batch.Batch }

func (r paidRegister) ListRegister(context.Context, tenancy.ID, query.RegisterFilter, listquery.Sort, pagination.Cursor, int) (query.BatchRegisterScan, error) {
	return query.BatchRegisterScan{Rows: []query.RegisterBatch{{Batch: r.b}}}, nil
}

func (r paidRegister) CountRegister(context.Context, tenancy.ID, query.RegisterFilter, int) (int, error) {
	return 1, nil
}

// The batches file leaves the purchase price out for a member who does not read purchase bills.
func TestInventoryExports_BatchPurchasePriceNeedsPurchaseBillsRead(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	paid := int64(18000)
	b, err := batch.NewImported(batch.ID(uuid.NewString()), product.ID(uuid.NewString()), tid, "", uuid.New(),
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: "k"}, batch.ImportSpec{BatchNumber: "NB24", PurchasePricePaise: &paid},
		time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	export := batchesExport(slog.New(slog.DiscardHandler), app.Application{Queries: app.Queries{
		ListBatchRegister: query.NewListBatchRegisterHandler(paidRegister{b}, policytest.Default(), time.Now),
	}})
	price := func(perms ...string) *int64 {
		ctx := authn.WithClaims(t.Context(), &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid.String(), Permissions: perms})
		rows, _, err := export.Page(ctx, query.ListBatchRegisterQuery{TenantID: tid})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		return rows[0].PurchasePricePaise
	}
	require.Nil(t, price())
	require.Equal(t, &paid, price(permission.IdentityPermissions.Purchase.Bills.Read))
}
