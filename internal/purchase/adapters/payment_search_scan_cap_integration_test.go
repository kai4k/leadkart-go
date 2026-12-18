//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 100,000 payments in one statement as the schema owner (foreign keys off: the key reads, not the
// supplier graph, are under test); the repository inserts one aggregate at a time.

package adapters_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// AC3b fix wave 3 (N3), the payments' side of TestReceiptSearch_AKeyReadStopsAtTheScanCap: a search's key reads stop at query.MaxSearchScan index
// rows of the typed prefix, the supplier and other filters applying to those rows outside the read. 100,000 payments (PAY-1 .. PAY-100000), a
// supplier of 20 of them.
func TestPaymentSearch_AKeyReadStopsAtTheScanCap(t *testing.T) {
	ctx := t.Context()
	tid := uuid.New()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "purchase.supplier_payments", Where: "tenant_id = $1", Args: []any{tid}})
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO purchase.supplier_payments (id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on, on_account_paise,
	        created_at, created_by_membership_id)
	   SELECT gen_random_uuid(), $1, g, CASE WHEN g % 5000 = 7 THEN md5('rare')::uuid ELSE md5('cap' || (g % 5000))::uuid END, 100 + (g * 37) % 700, 'neft', '',
	          current_date - (g % 400), 100 + (g * 37) % 700, now() - (g || ' seconds')::interval, gen_random_uuid()
	   FROM generate_series(1, 100000) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE purchase.supplier_payments`)
	require.NoError(t, err)
	var rare uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('rare')::uuid`).Scan(&rare))

	pool := purchasePool(t)
	reader := adapters.PaymentReader{Reader: adapters.NewReader(pool, pg.NewTransactor(pool))}
	list := func(prefix string) error {
		_, lerr := reader.ListPage(ctx, tenant.ID(tid.String()), query.PaymentFilter{SupplierID: rare.String(),
			Search: &query.PaymentSearch{NumberPrefix: prefix, ReferencePrefix: "no-such-reference"}}, listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 50)
		return lerr
	}
	require.ErrorIs(t, list("PAY-"), query.ErrSearchTooBroad, "a prefix of 100,000 numbers, the rare supplier's 20 among them")
	require.NoError(t, list("PAY-123"), "PAY-123 starts 111 numbers: under the cap, however rare the supplier")

	st := pgtest.ShippedStatement(t, "sql/payments.sql", "CountPaymentSearchKeys")
	args := st.Args(t, nil, map[string]any{"tenant_id": tid.String(), "number_prefix": "PAY-", "reference_prefix": "no-such-reference", "supplier_id": rare.String(),
		"methods": []string{}, "statuses": []string{}, "probe_limit": query.MaxSearchKeys + 1, "scan_cap": query.MaxSearchScan})
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	rlstest.SetSessionTenant(t, ctx, tx, tid.String())
	var raw []byte
	require.NoError(t, tx.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+st.SQL, args...).Scan(&raw))
	require.NoError(t, tx.Rollback(ctx))
	var plan []struct {
		Plan struct {
			Hit  int64 `json:"Shared Hit Blocks"`  //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
			Read int64 `json:"Shared Read Blocks"` //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
		} `json:"Plan"` //nolint:tagliatelle // EXPLAIN names its keys
	}
	require.NoError(t, json.Unmarshal(raw, &plan))
	buffers := plan[0].Plan.Hit + plan[0].Plan.Read
	require.Less(t, buffers, int64(2_500), "the count read %d buffers: %s", buffers, raw)
}
