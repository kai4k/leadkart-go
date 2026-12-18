//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 100,000 receipts and 5,000 customer accounts in two statements as the schema owner (foreign keys
// off: the walks, not the order graph, are under test); the repository inserts one aggregate at a time.

package adapters_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// seedScopeCompany seeds the company of the strategy tests: 100,000 receipts of 5,000 customers (md5('scope' || k), 20 each), each with an account,
// as the schema owner (foreign keys off), given back when the test ends. It answers the company and the owner connection.
func seedScopeCompany(t *testing.T) (uuid.UUID, *pgx.Conn) {
	t.Helper()
	ctx := t.Context()
	tid := uuid.New()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.receipts", Where: "tenant_id = $1", Args: []any{tid}},
		pgtest.Rows{Table: "orders.customer_accounts", Where: "tenant_id = $1", Args: []any{tid}})
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise,
	        earmark, earmark_reason, created_at, created_by_membership_id)
	   SELECT gen_random_uuid(), $1, 9000 + g, md5('scope' || (g % 5000))::uuid, 100 + (g * 37) % 700, 'upi', current_date - (g % 400), 100 + (g * 37) % 700,
	          'none', '', now() - (g || ' seconds')::interval, gen_random_uuid()
	   FROM generate_series(0, 99999) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.customer_accounts (tenant_id, customer_lead_id, hold, hold_reason, version, created_by_membership_id,
	        updated_by_membership_id, updated_at)
	   SELECT $1, md5('scope' || k)::uuid, 'auto', '', 1, gen_random_uuid(), gen_random_uuid(), now() FROM generate_series(0, 4999) k`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE orders.receipts`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE orders.customer_accounts`)
	require.NoError(t, err)

	return tid, owner
}

// LF-SB (review I2): a company of 100,000 receipts of 5,000 customers (20 each), each with an account. A rep's scope is every lead assigned to them, most of them
// prospects: 2,000 leads of which 20 are customers, 300 customers (6%), 2,000 customers (40%). A scope of up to 200 paying customers is read per customer and
// merged, a wider one is a residual of the company walk; each is paged to its end in every sort and equals the scope's receipts sorted here.
func TestReceiptList_AScopePagedToItsEndAnswersItsReceipts(t *testing.T) {
	ctx := t.Context()
	tid, owner := seedScopeCompany(t)
	// a scope: the first `customers` customers and, to make `ids` leads, prospects who never paid
	scopeOf := func(customers, ids int) []string {
		rows, qerr := owner.Query(ctx, `SELECT (CASE WHEN k < $1 THEN md5('scope' || k) ELSE md5('prospect' || k) END)::uuid::text FROM generate_series(0, $2::int - 1) k`, customers, ids)
		require.NoError(t, qerr)
		out, cerr := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, cerr)
		return out
	}
	type receipt struct {
		id         string
		amount     int64
		receivedOn string
	}
	all := func(scope []string) []receipt {
		rows, qerr := owner.Query(ctx, `SELECT id::text, amount_paise, received_on::text FROM orders.receipts WHERE tenant_id = $1 AND customer_lead_id = ANY($2::uuid[])`, tid, scope)
		require.NoError(t, qerr)
		out, cerr := pgx.CollectRows(rows, func(r pgx.CollectableRow) (receipt, error) {
			var x receipt
			return x, r.Scan(&x.id, &x.amount, &x.receivedOn)
		})
		require.NoError(t, cerr)
		return out
	}

	pool := ordersPool(t)
	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))
	const page = 500 // a page of a scope of 40,000 receipts is 80 reads, not 2,000
	for _, tc := range []struct {
		name           string
		customers, ids int
	}{
		{"2,000 leads of which 20 are customers", 20, 2000},
		{"300 customers, 6% of the company's", 300, 2000},
		{"2,000 customers, 40% of the company's", 2000, 2000},
	} {
		scope := scopeOf(tc.customers, tc.ids)
		for _, sort := range []listquery.Sort{{Key: "date", Dir: listquery.Desc}, {Key: "date", Dir: listquery.Asc},
			{Key: "amount", Dir: listquery.Desc}, {Key: "amount", Dir: listquery.Asc}} {
			want := all(scope)
			slices.SortFunc(want, func(a, b receipt) int {
				c := strings.Compare(a.receivedOn, b.receivedOn)
				if sort.Key == "amount" {
					c = int(a.amount - b.amount)
				}
				if c == 0 {
					c = strings.Compare(a.id, b.id)
				}
				if sort.Dir == listquery.Desc {
					c = -c
				}
				return c
			})
			got := receiptIDsToEnd(t, reader, tid.String(), query.ReceiptFilter{RestrictToLeads: true, LeadIDs: scope}, sort, page)
			wantIDs := make([]string, len(want))
			for i, r := range want {
				wantIDs[i] = r.id
			}
			require.Equal(t, wantIDs, got, "%s, %s", tc.name, sort)
		}
	}

}

// scopeOf is a rep's scope: the first `customers` customers of seedScopeCompany and prospects who never paid, `ids` leads in all.
func scopeOf(t *testing.T, owner *pgx.Conn, customers, ids int) []string {
	t.Helper()
	rows, err := owner.Query(t.Context(), `SELECT (CASE WHEN k < $1 THEN md5('scope' || k) ELSE md5('prospect' || k) END)::uuid::text FROM generate_series(0, $2::int - 1) k`, customers, ids)
	require.NoError(t, err)
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return out
}

// requestsOf pages a read as a client does and counts its requests: those until the first page is full, and those to the end of the list.
func requestsOf(t *testing.T, reader *adapters.ReceiptReader, tid string, f query.ReceiptFilter, sort listquery.Sort, page int) (toFill, toEnd, rows int) {
	t.Helper()
	cursor := pagination.Cursor{}
	for toEnd = 1; toEnd < 10_000; toEnd++ {
		scan, err := reader.ListReceiptsPage(t.Context(), tenant.ID(tid), f, sort, cursor, page)
		require.NoError(t, err)
		rows += len(scan.Rows)
		if toFill == 0 && rows >= page {
			toFill = toEnd
		}
		switch {
		case len(scan.Rows) >= page:
			last := scan.Rows[len(scan.Rows)-1]
			cursor = pagination.Cursor{ID: last.ID, SortValue: last.ReceivedOn}
			if sort.Key == "amount" {
				amount := last.AmountPaise
				cursor = pagination.Cursor{ID: last.ID, Num: &amount}
			}
		case scan.Resume != nil:
			cursor = pagination.Cursor{ID: scan.Resume.ID, SortValue: scan.Resume.ReceivedOn}
			if sort.Key == "amount" {
				amount := scan.Resume.AmountPaise
				cursor = pagination.Cursor{ID: scan.Resume.ID, Num: &amount}
			}
		default:
			return toFill, toEnd, rows
		}
	}
	require.FailNow(t, "the read never reached the end of its index")
	return 0, 0, 0
}

// Review I2 (the ruling AC3b I1 restored): a rep whose paying customers are few reads a full first page in ONE request, not the 13 a walk of the
// company's index with the scope as a residual needs when the rep's share of the company is 0.4% (20 paying customers of 2,000 leads, 400
// receipts of 100,000), and the whole list in receipts / page requests, not about a hundred.
func TestReceiptList_ARepWithFewCustomersFillsAPageInOneRequest(t *testing.T) {
	tid, owner := seedScopeCompany(t)
	pool := ordersPool(t)
	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))
	scope := scopeOf(t, owner, 20, 2000)
	f := query.ReceiptFilter{RestrictToLeads: true, LeadIDs: scope}
	for _, sort := range []listquery.Sort{{Key: "date", Dir: listquery.Desc}, {Key: "amount", Dir: listquery.Asc}} {
		toFill, toEnd, rows := requestsOf(t, reader, tid.String(), f, sort, 50)
		t.Logf("%s: first page full after %d request(s), the list ends after %d (%d receipts)", sort, toFill, toEnd, rows)
		require.Equal(t, 400, rows, sort.String())
		require.Equal(t, 1, toFill, "%s: a full first page is one request", sort)
		require.Equal(t, 9, toEnd, "%s: 400 receipts at 50 a page: eight full pages and the read that finds the end (the handler reads one look-ahead row more and spares it)", sort)
	}
}

// Review I2-b (ruling): a rep's scope is read by one of three paths, picked by k, the paying customers it reduces to (counted once, stopping at 201), and
// by p, the rows the reader is asked for (a page and its look-ahead row):
//   - no filter, k x p <= 10,200 (200 x 51): ONE statement, a LATERAL of each customer's index under a LIMIT p, merged and cut by its own;
//   - a filter or a typed text, k <= 19: each customer's walk in ONE pgx batch (one round trip), each with an equal share of the scan budget;
//   - anything else: the company's walk with the scope (and the filter) as residuals.
//
// Both sides of every boundary: k x p = 10,200 and 10,251, and k = 19 and 20 with a filter.
func TestReceiptList_AScopeIsReadByTheOneStatementTheBatchOrTheCompanyWalk(t *testing.T) {
	tid, owner := seedScopeCompany(t)
	counter := pgtest.NewQueryCounter()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN())
	require.NoError(t, err)
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))
	sort := listquery.Sort{Key: "date", Dir: listquery.Desc}
	const merged, batch, walk = "ListReceiptKeysOfScopeByDateDesc", "WalkReceiptsByDateDescBatch", "WalkReceiptsByDateDesc"
	for _, tc := range []struct {
		name                                  string
		customers, limit                      int
		filtered                              bool
		mergedStmts, batchStmts, walkStmts, b int // the statements of each path and the batches sent
	}{
		{"no filter, 200 x 51 = 10,200: one statement", adapters.ScopeMaxCustomers, 51, false, 1, 0, 0, 0},
		{"no filter, 201 customers (201 x 51 = 10,251): the company's walk", adapters.ScopeMaxCustomers + 1, 51, false, 0, 0, 1, 0},
		{"no filter, 50 x 201 = 10,050: one statement", 50, 201, false, 1, 0, 0, 0},
		{"no filter, 51 x 201 = 10,251: the company's walk", 51, 201, false, 0, 0, 1, 0},
		{"a filter, 19 customers: one batch of 19 walks", adapters.ScopeBatchMaxCustomers, 51, true, 0, adapters.ScopeBatchMaxCustomers, 0, 1},
		{"a filter, 20 customers: the company's walk", adapters.ScopeBatchMaxCustomers + 1, 51, true, 0, 0, 1, 0},
	} {
		scope := scopeOf(t, owner, tc.customers, 1000)
		counter.Reset()
		f := query.ReceiptFilter{RestrictToLeads: true, LeadIDs: scope}
		if tc.filtered {
			f.Methods = []string{"upi"}
		}
		scan, err := reader.ListReceiptsPage(t.Context(), tenant.ID(tid.String()), f, sort, pagination.Cursor{}, tc.limit)
		require.NoError(t, err, tc.name)
		counts := counter.Counts()
		require.Equal(t, 1, counts["ListReceiptCustomersOfScope"], "%s: the scope is reduced once", tc.name)
		require.Equal(t, tc.mergedStmts, counts[merged], "%s: merged statements", tc.name)
		require.Equal(t, tc.batchStmts, counts[batch], "%s: batched walks", tc.name)
		require.Equal(t, tc.walkStmts, counts[walk], "%s: company walks", tc.name)
		require.Equal(t, tc.b, counter.Batches(), "%s: batches sent", tc.name)
		if tc.mergedStmts+tc.batchStmts > 0 {
			require.Len(t, scan.Rows, tc.limit, "%s: a full page", tc.name)
		}
	}
}

// Review N1: with a filter, a scope with one big customer among many small ones was starved by an equal share of the budget (every walk 5 entries: ~600 requests
// of 200 statements to the end). A scope of 20 or more customers with a filter is the company's walk: 200 customers, one with 3,000 receipts and 199 with 37, asked
// for cash receipts only, reaches its end in about the company walk's count and never sends the per-customer batch.
func TestReceiptList_AFilteredScopeWithOneBigCustomerTakesTheCompanyWalk(t *testing.T) {
	ctx := t.Context()
	tid := uuid.New()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.receipts", Where: "tenant_id = $1", Args: []any{tid}})
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise,
	        earmark, earmark_reason, created_at, created_by_membership_id)
	   SELECT gen_random_uuid(), $1, 50000 + g, md5('skew' || CASE WHEN g < 3000 THEN 0 ELSE 1 + (g - 3000) % 199 END)::uuid, 100 + (g * 37) % 900,
	          CASE WHEN g % 4 = 0 THEN 'cash' ELSE 'upi' END, current_date - (g % 300), 100 + (g * 37) % 900, 'none', '', now() - (g || ' seconds')::interval, gen_random_uuid()
	   FROM generate_series(0, 10362) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE orders.receipts`)
	require.NoError(t, err)
	rows, err := owner.Query(ctx, `SELECT md5('skew' || k)::uuid::text FROM generate_series(0, 199) k`)
	require.NoError(t, err)
	scope, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)

	counter := pgtest.NewQueryCounter()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN())
	require.NoError(t, err)
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))
	f := query.ReceiptFilter{RestrictToLeads: true, LeadIDs: scope, Methods: []string{"cash"}}
	toFill, toEnd, got := requestsOf(t, reader, tid.String(), f, listquery.Sort{Key: "date", Dir: listquery.Desc}, 50)
	t.Logf("a filtered scope of 200 customers, one of 3,000 receipts: first page full after %d request(s), the end after %d (%d receipts)", toFill, toEnd, got)
	require.Equal(t, 2591, got, "every cash receipt of the scope (10,363 / 4, rounded up)")
	require.LessOrEqual(t, toEnd, 80, "about the company walk's count (the old equal share took ~600)")
	require.Zero(t, counter.Counts()["WalkReceiptsByDateDescBatch"], "no per-customer batch for 200 customers")
	require.Zero(t, counter.Batches())
}

// A residual in a scoped read spends the scan budget split across the customers' walks, and the page is complete only up to the earliest key a walk
// stopped at: 19 customers of 60 receipts each (and 20: the company's walk), every third a cash one, the scope asking for cash only. Each walk gets 33 entries of
// its 60, so every walk stops before its end and the merge must resume at the earliest stop, in every sort, and still answer exactly the scope's
// cash receipts.
func TestReceiptList_AScopedReadWithAResidualPagesToItsEnd(t *testing.T) {
	ctx := t.Context()
	tid := uuid.New()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.receipts", Where: "tenant_id = $1", Args: []any{tid}})
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise,
	        earmark, earmark_reason, created_at, created_by_membership_id)
	   SELECT gen_random_uuid(), $1, 20000 + g, md5('res' || (g % 20))::uuid, 100 + (g * 37) % 90, CASE WHEN g % 3 = 0 THEN 'cash' ELSE 'upi' END,
	          current_date - (g % 25), 100 + (g * 37) % 90, 'none', '', now() - (g || ' minutes')::interval, gen_random_uuid()
	   FROM generate_series(0, 1199) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE orders.receipts`)
	require.NoError(t, err)
	rows, err := owner.Query(ctx, `SELECT md5('res' || k)::uuid::text FROM generate_series(0, 19) k`)
	require.NoError(t, err)
	scope, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)

	pool := ordersPool(t)
	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))
	for _, customers := range []int{adapters.ScopeBatchMaxCustomers, adapters.ScopeBatchMaxCustomers + 1} { // the per-customer batch, then the company walk
		f := query.ReceiptFilter{RestrictToLeads: true, LeadIDs: scope[:customers], Methods: []string{"cash"}}
		for _, sort := range []listquery.Sort{{Key: "date", Dir: listquery.Desc}, {Key: "date", Dir: listquery.Asc},
			{Key: "amount", Dir: listquery.Desc}, {Key: "amount", Dir: listquery.Asc}} {
			type receipt struct {
				id     string
				amount int64
				on     string
			}
			rows, qerr := owner.Query(ctx, `SELECT id::text, amount_paise, received_on::text FROM orders.receipts WHERE tenant_id = $1 AND method = 'cash' AND customer_lead_id = ANY($2::uuid[])`, tid, scope[:customers])
			require.NoError(t, qerr)
			want, cerr := pgx.CollectRows(rows, func(r pgx.CollectableRow) (receipt, error) {
				var x receipt
				return x, r.Scan(&x.id, &x.amount, &x.on)
			})
			require.NoError(t, cerr)
			slices.SortFunc(want, func(a, b receipt) int {
				c := strings.Compare(a.on, b.on)
				if sort.Key == "amount" {
					c = int(a.amount - b.amount)
				}
				if c == 0 {
					c = strings.Compare(a.id, b.id)
				}
				if sort.Dir == listquery.Desc {
					c = -c
				}
				return c
			})
			wantIDs := make([]string, len(want))
			for i, r := range want {
				wantIDs[i] = r.id
			}
			require.Equal(t, wantIDs, receiptIDsToEnd(t, reader, tid.String(), f, sort, 25), "%d customers, %s", customers, sort)
		}
	}
}

// Review N3 (ruling): the reduction examines at most ScopeLeadProbes of the scope's leads. A scope of that many leads with few payers is reduced and
// read per customer (one statement); one lead more is a scope too large to decide cheaply: no reduction at all, the company's walk with the scope as a
// residual.
func TestReceiptList_AScopeOfMoreLeadsThanTheReductionExaminesIsTheCompanyWalk(t *testing.T) {
	tid, owner := seedScopeCompany(t)
	counter := pgtest.NewQueryCounter()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN())
	require.NoError(t, err)
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))
	sort := listquery.Sort{Key: "date", Dir: listquery.Desc}
	for _, tc := range []struct{ leads, reductions, merged, walks int }{
		{adapters.ScopeLeadProbes, 1, 1, 0},
		{adapters.ScopeLeadProbes + 1, 0, 0, 1},
	} {
		counter.Reset()
		scope := scopeOf(t, owner, 20, tc.leads)
		scan, err := reader.ListReceiptsPage(t.Context(), tenant.ID(tid.String()), query.ReceiptFilter{RestrictToLeads: true, LeadIDs: scope}, sort, pagination.Cursor{}, 51)
		require.NoError(t, err)
		counts := counter.Counts()
		require.Equal(t, tc.reductions, counts["ListReceiptCustomersOfScope"], "%d leads: reductions", tc.leads)
		require.Equal(t, tc.merged, counts["ListReceiptKeysOfScopeByDateDesc"], "%d leads: one-statement reads", tc.leads)
		require.Equal(t, tc.walks, counts["WalkReceiptsByDateDesc"], "%d leads: company walks", tc.leads)
		require.NotEmpty(t, scan.Rows, "%d leads", tc.leads)
	}
}
