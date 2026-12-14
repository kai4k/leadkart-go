//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; two short seeded reads.
// arch-test:parallel-safe — fresh tenant ids, RLS isolation.

package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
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

// The query itself is held by RLS, not by the reader's filter: in one company's transaction, naming
// another company as the tenant finds no row.
func TestListProductFacts_NamingAnotherTenantFindsNothing(t *testing.T) {
	t.Parallel()
	mine, theirs := newStockRig(t), newStockRig(t)
	foreign := theirs.product(t, product.Spec{DosageForm: "Tablet"})
	pool := repoFixture(t)
	foreignID, other := uuid.MustParse(foreign.String()), uuid.MustParse(theirs.tid.String())
	err := pg.NewTransactor(pool).JoinTxPgxTenant(mine.ctx, mine.tid.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := db.New(pool).WithTx(tx).ListProductFacts(ctx, db.ListProductFactsParams{TenantID: pgconv.PgUUID(other), Ids: []pgtype.UUID{pgconv.PgUUID(foreignID)}})
		require.NoError(t, qerr)
		require.Empty(t, rows, "the owner's transaction cannot see the other company's product")
		return nil
	})
	require.NoError(t, err)
}

// The product key probes check the company themselves, not only through RLS (review HS M5): the company
// check sits outside the LIMIT 1 probe, and a platform session sees every company's products, so only
// that check keeps another company's product out. Asked for one product of each company in the name of
// one, each read answers that company's product alone.
func TestProductKeyProbes_CheckTheCompanyThemselves_NotOnlyThroughRLS(t *testing.T) {
	t.Parallel()
	mine, theirs := newStockRig(t), newStockRig(t)
	own := uuid.MustParse(mine.product(t, product.Spec{DosageForm: "Tablet"}).String())
	foreign := uuid.MustParse(theirs.product(t, product.Spec{DosageForm: "Tablet"}).String())
	pool := repoFixture(t)
	asked, company := []pgtype.UUID{pgconv.PgUUID(own), pgconv.PgUUID(foreign)}, pgconv.PgUUID(uuid.MustParse(mine.tid.String()))
	for name, read := range map[string]func(ctx context.Context, q *db.Queries) ([]pgtype.UUID, error){
		"HomeProductNames": func(ctx context.Context, q *db.Queries) ([]pgtype.UUID, error) {
			rows, err := q.HomeProductNames(ctx, db.HomeProductNamesParams{Ids: asked, TenantID: company})
			return idsOf(rows, func(r db.HomeProductNamesRow) pgtype.UUID { return r.ID }), err
		},
		"ListProductFacts": func(ctx context.Context, q *db.Queries) ([]pgtype.UUID, error) {
			rows, err := q.ListProductFacts(ctx, db.ListProductFactsParams{Ids: asked, TenantID: company})
			return idsOf(rows, func(r db.ListProductFactsRow) pgtype.UUID { return r.ID }), err
		},
		"ListProductPrices": func(ctx context.Context, q *db.Queries) ([]pgtype.UUID, error) {
			rows, err := q.ListProductPrices(ctx, db.ListProductPricesParams{Ids: asked, TenantID: company, MinSellable: pgconv.PgDate(fixedNow)})
			return idsOf(rows, func(r db.ListProductPricesRow) pgtype.UUID { return r.ID }), err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			tx, err := pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			rlstest.SetSessionPlatformLocal(t, ctx, tx)
			got, err := read(ctx, db.New(pool).WithTx(tx))
			require.NoError(t, err)
			require.Equal(t, []pgtype.UUID{pgconv.PgUUID(own)}, got, "the platform session sees both products; the statement answers the asked company's alone")
		})
	}
}

func idsOf[R any](rows []R, id func(R) pgtype.UUID) []pgtype.UUID {
	out := make([]pgtype.UUID, 0, len(rows))
	for _, r := range rows {
		out = append(out, id(r))
	}
	return out
}
