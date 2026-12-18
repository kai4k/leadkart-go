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

// Review I2: the switch is on the reduced scope, a count the request knows. A scope of 200 paying customers is walked per customer and merged (one
// statement a customer, one reduction); one of 201 is the company's walk with the scope as a residual (one walk statement). The result is the
// scope's receipts either way.
func TestReceiptList_AScopeOfTwoHundredCustomersMergesAndOfTwoHundredAndOneWalksTheCompany(t *testing.T) {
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
	walks := func() (merged, reductions int) {
		for name, n := range counter.Counts() {
			if strings.HasPrefix(name, "WalkReceipts") {
				merged += n
			}
			if name == "ListReceiptCustomersOfScope" {
				reductions = n
			}
		}
		return merged, reductions
	}
	for _, tc := range []struct {
		customers, walkStatements int
	}{{query.MaxReceiptSearchCustomers, query.MaxReceiptSearchCustomers}, {query.MaxReceiptSearchCustomers + 1, 1}} {
		scope := scopeOf(t, owner, tc.customers, 1000)
		counter.Reset()
		scan, err := reader.ListReceiptsPage(t.Context(), tenant.ID(tid.String()), query.ReceiptFilter{RestrictToLeads: true, LeadIDs: scope}, sort, pagination.Cursor{}, 50)
		require.NoError(t, err)
		require.Len(t, scan.Rows, 50)
		statements, reductions := walks()
		require.Equal(t, tc.walkStatements, statements, "%d paying customers: walk statements", tc.customers)
		require.Equal(t, 1, reductions, "%d paying customers: the scope is reduced once", tc.customers)
	}
}

// A residual in a scoped read spends the scan budget split across the customers' walks, and the page is complete only up to the earliest key a walk
// stopped at: 30 customers of 60 receipts each, every third a cash one, the scope asking for cash only. Each walk gets 33 entries of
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
	   SELECT gen_random_uuid(), $1, 20000 + g, md5('res' || (g % 30))::uuid, 100 + (g * 37) % 90, CASE WHEN g % 3 = 0 THEN 'cash' ELSE 'upi' END,
	          current_date - (g % 25), 100 + (g * 37) % 90, 'none', '', now() - (g || ' minutes')::interval, gen_random_uuid()
	   FROM generate_series(0, 1799) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE orders.receipts`)
	require.NoError(t, err)
	rows, err := owner.Query(ctx, `SELECT md5('res' || k)::uuid::text FROM generate_series(0, 29) k`)
	require.NoError(t, err)
	scope, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)

	pool := ordersPool(t)
	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))
	f := query.ReceiptFilter{RestrictToLeads: true, LeadIDs: scope, Methods: []string{"cash"}}
	for _, sort := range []listquery.Sort{{Key: "date", Dir: listquery.Desc}, {Key: "date", Dir: listquery.Asc},
		{Key: "amount", Dir: listquery.Desc}, {Key: "amount", Dir: listquery.Asc}} {
		type receipt struct {
			id     string
			amount int64
			on     string
		}
		rows, qerr := owner.Query(ctx, `SELECT id::text, amount_paise, received_on::text FROM orders.receipts WHERE tenant_id = $1 AND method = 'cash'`, tid)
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
		require.Equal(t, wantIDs, receiptIDsToEnd(t, reader, tid.String(), f, sort, 25), sort.String())
	}
}
