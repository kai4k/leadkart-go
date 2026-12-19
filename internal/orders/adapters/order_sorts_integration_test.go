//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; each case is a few short tenant-scoped txs.
// arch-test:raw-sql-justified — seeds a few orders as the schema owner (FK triggers off): an invoiced or dispatched
// order otherwise takes the whole fulfilment flow.

package adapters_test

import (
	"cmp"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// Each sort pages through the whole order list two rows at a time, ties broken by id, and the amount, invoiced,
// dispatched, number and status filters narrow it.
func TestOrderSorts_OrderAndPagesAgree(t *testing.T) {
	ctx := t.Context()
	pool := ordersPool(t)
	reader := adapters.NewOrderReader(pool, pg.NewTransactor(pool))
	tid := tenant.ID(uuid.NewString())
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.orders", Where: "tenant_id = $1", Args: []any{tid.String()}})
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)

	var docs []sortedDoc
	states := []string{"confirmed", "packed", "delivered"}
	for i, seed := range []struct {
		day    int
		amount int64
	}{{1, 9000}, {2, 7000}, {2, 9000}, {3, 5000}, {4, 9000}, {5, 8000}, {5, 8000}} {
		d := sortedDoc{
			id: uuid.NewString(), at: time.Date(2026, 11, seed.day, 10, 0, 0, 0, time.UTC),
			amount: seed.amount, number: int64(i + 1),
		}
		var invoice, dispatched any
		if i < 3 {
			invoice = uuid.NewString()
		}
		if i < 2 {
			dispatched = d.at
		}
		_, err := owner.Exec(ctx, `INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, created_at,
				created_by_membership_id, number_seq, seller_membership_id, company_state_code, place_of_supply, round_off_rule,
				grand_total_paise, subtotal_paise, invoice_id, dispatched_at)
			VALUES ($1, $2, gen_random_uuid(), gen_random_uuid(), $3, $4, gen_random_uuid(), $5, gen_random_uuid(), '29', '29', false, $6, $6, $7, $8)`,
			d.id, tid.String(), states[i%3], d.at, d.number, d.amount, invoice, dispatched)
		require.NoError(t, err)
		docs = append(docs, d)
	}
	list := func(f query.OrderListFilter, cur pagination.Cursor, limit int) []string {
		t.Helper()
		got, err := reader.ListOrders(t.Context(), tid, f, cur, limit)
		require.NoError(t, err)
		ids := []string{}
		for _, v := range got {
			ids = append(ids, v.ID)
		}
		return ids
	}

	for _, sort := range []listquery.Sort{
		{Key: "placed", Dir: listquery.Desc}, {Key: "placed", Dir: listquery.Asc},
		{Key: "amount", Dir: listquery.Desc}, {Key: "amount", Dir: listquery.Asc},
	} {
		want := slices.Clone(docs)
		slices.SortFunc(want, func(a, b sortedDoc) int {
			order := a.at.Compare(b.at)
			if sort.Key == "amount" {
				order = cmp.Compare(a.amount, b.amount)
			}
			order = cmp.Or(order, cmp.Compare(a.id, b.id))
			if sort.Dir == listquery.Desc {
				return -order
			}
			return order
		})
		var got, wantIDs []string
		var cursor pagination.Cursor
		for range len(docs) {
			page := list(query.OrderListFilter{Sort: sort}, cursor, 2)
			if len(page) == 0 {
				break
			}
			got = append(got, page...)
			last := docs[slices.IndexFunc(docs, func(d sortedDoc) bool { return d.id == page[len(page)-1] })]
			cursor = pagination.Cursor{ID: last.id, SortValue: last.at}
			if sort.Key == "amount" {
				cursor = pagination.Cursor{ID: last.id, Num: &last.amount}
			}
		}
		for _, d := range want {
			wantIDs = append(wantIDs, d.id)
		}
		require.Equal(t, wantIDs, got, sort.String())
	}

	ids := func(i ...int) []string {
		out := []string{}
		for _, n := range i {
			out = append(out, docs[n].id)
		}
		return out
	}
	low, high := int64(7000), int64(8000)
	require.ElementsMatch(t, ids(1, 5, 6), list(query.OrderListFilter{AmountMin: &low, AmountMax: &high}, pagination.Cursor{}, 50))
	require.ElementsMatch(t, ids(0, 1, 2), list(query.OrderListFilter{Invoiced: true}, pagination.Cursor{}, 50))
	require.ElementsMatch(t, ids(0, 1), list(query.OrderListFilter{Dispatched: true}, pagination.Cursor{}, 50))
	number := docs[3].number
	require.Equal(t, ids(3), list(query.OrderListFilter{NumberSeq: &number}, pagination.Cursor{}, 50))
	require.ElementsMatch(t, ids(0, 1, 3, 4, 6), list(query.OrderListFilter{Statuses: []string{"confirmed", "packed"}}, pagination.Cursor{}, 50))
}
