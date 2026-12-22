//go:build integration

// arch-test:no-timeout-needed — per-test clone database; each case is a few short tenant-scoped txs.

package adapters_test

import (
	"cmp"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

type sortedDoc struct {
	id     string
	at     time.Time
	amount int64
	number int64
}

// Each sort pages through the whole list two rows at a time, ties broken by id, and the amount filter and the number
// narrow it.
func TestQuotationSorts_OrderAndPagesAgree(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewQuotationRepository(pool, tx)
	reader := adapters.NewQuotationReader(pool, tx)
	tid := tenant.ID(uuid.NewString())
	lead := uuid.NewString()

	var docs []sortedDoc
	for i, seed := range []struct {
		day  int
		sale int64
	}{{1, 9000}, {2, 7000}, {2, 9000}, {3, 5000}, {4, 9000}, {5, 8000}, {5, 8000}} {
		line := sampleLineItem()
		line.UnitSalePaise = seed.sale
		d := sortedDoc{at: time.Date(2026, 11, seed.day, 10, 0, 0, 0, time.UTC), number: int64(i + 1)}
		q, err := quotation.New(quotation.NewInput{
			NumberSeq: d.number, ID: quotation.ID(uuid.NewString()), TenantID: tid,
			CustomerLeadID: quotation.CustomerLeadID(lead), InitialItems: []quotation.LineItem{line},
			CreatedByMembershipID: membership.ID(uuid.NewString()), Now: d.at, TaxBasis: quotationtest.Within,
		})
		require.NoError(t, err)
		require.NoError(t, repo.Add(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), q))
		totals, err := q.CurrentRevision().Totals(gsttax.Sales{})
		require.NoError(t, err)
		d.id, d.amount = q.ID().String(), totals.GrandTotalPaise
		docs = append(docs, d)
	}
	list := func(f query.QuotationListFilter, cur pagination.Cursor, limit int) []string {
		t.Helper()
		got, err := reader.ListQuotations(t.Context(), tid, f, cur, limit)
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
			page := list(query.QuotationListFilter{Sort: sort}, cursor, 2)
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

	low, high := docs[1].amount, docs[5].amount
	ranged := list(query.QuotationListFilter{AmountMin: &low, AmountMax: &high}, pagination.Cursor{}, 50)
	require.ElementsMatch(t, []string{docs[1].id, docs[5].id, docs[6].id}, ranged, "both amount bounds are inclusive")
	number := docs[3].number
	require.Equal(t, []string{docs[3].id}, list(query.QuotationListFilter{NumberSeq: &number}, pagination.Cursor{}, 50))
}
