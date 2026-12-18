//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 20,000 receipts in one statement as the schema owner (foreign keys off: the reads, not the order graph, are under test).

package adapters_test

import (
	"context"
	"regexp"
	"strings"
	"sync"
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

// statementTracer records the name of every sqlc statement a pool runs.
type statementTracer struct {
	mu    sync.Mutex
	names []string
}

var statementNameRE = regexp.MustCompile(`-- name: (\w+)`)

func (s *statementTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(data.SQL)), "begin") {
		s.mu.Lock()
		s.names = append(s.names, "BEGIN "+strings.ToLower(strings.TrimSpace(data.SQL)))
		s.mu.Unlock()
	}
	if m := statementNameRE.FindStringSubmatch(data.SQL); m != nil {
		s.mu.Lock()
		s.names = append(s.names, m[1])
		s.mu.Unlock()
	}
	return ctx
}

func (*statementTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *statementTracer) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.names
	s.names = nil
	return out
}

// AC3b fix wave 4 (I1): a scoped read (a rep's or a team's scope) is read per customer, whatever the company looks like: it reduces the scope to
// its paying customers and walks them in chunks, never the company's date or amount walk. Here the company has no customer account rows at
// all (a company that never set terms), the case in which a share of accounts says nothing about the payers.
func TestReceiptList_AScopeIsAlwaysReadPerCustomer_WhateverTheCompanyHolds(t *testing.T) {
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
	   SELECT gen_random_uuid(), $1, 9000 + g, md5('percustomer' || (g % 2000))::uuid, 100 + (g * 37) % 700, 'upi', current_date - (g % 400), 100 + (g * 37) % 700,
	          'none', '', now() - (g || ' seconds')::interval, gen_random_uuid()
	   FROM generate_series(0, 19999) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE orders.receipts`)
	require.NoError(t, err)

	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN())
	require.NoError(t, err)
	tracer := &statementTracer{}
	cfg.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))

	for _, customers := range []int{20, 200, 201, 300, 2000} {
		rows, qerr := owner.Query(ctx, `SELECT (CASE WHEN k < $1 THEN md5('percustomer' || k) ELSE md5('prospect' || k) END)::uuid::text FROM generate_series(0, 1999) k`, customers)
		require.NoError(t, qerr)
		scope, cerr := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, cerr)
		for _, sort := range []listquery.Sort{{Key: "date", Dir: listquery.Desc}, {Key: "date", Dir: listquery.Asc},
			{Key: "amount", Dir: listquery.Desc}, {Key: "amount", Dir: listquery.Asc}} {
			tracer.take()
			got, lerr := reader.ListReceiptsPage(ctx, tenant.ID(tid.String()), query.ReceiptFilter{RestrictToLeads: true, LeadIDs: scope}, sort, pagination.Cursor{}, 50)
			require.NoError(t, lerr)
			require.Len(t, got, 50, "%d customers, %s", customers, sort)
			begun := false
			for _, name := range tracer.take() {
				if strings.HasPrefix(name, "BEGIN ") {
					begun = true
					require.Contains(t, name, "repeatable read", "%d customers, %s: the chunks of a scoped read are one snapshot", customers, sort)
					require.Contains(t, name, "read only", "%d customers, %s", customers, sort)
					continue
				}
				require.Regexp(t, `^(ListReceiptCustomersOfScope|ListReceiptsOfCustomersBy(Date|Amount)(Asc|Desc))$`, name,
					"%d customers, %s: a scoped read runs the scope's reduction and the per-customer walk, nothing of the company's", customers, sort)
			}
			require.True(t, begun, "%d customers, %s: the read began its transaction", customers, sort)
		}
	}
}
