//go:build integration

// arch-test:no-timeout-needed — per-test clone database; each case is a few short tenant-scoped txs.

package adapters_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

func seedOrderAt(t *testing.T, repo *adapters.OrderRepository, tid tenancy.ID, lead string, at time.Time) *order.Order {
	t.Helper()
	o, err := order.New(order.NewInput{NumberSeq: at.UnixNano(),
		ID:                    order.ID(uuid.NewString()),
		TenantID:              tid,
		ApprovedQuotationID:   quotation.ID(uuid.NewString()),
		CustomerLeadID:        quotation.CustomerLeadID(lead),
		ConfirmedItems:        []quotation.LineItem{sampleLineItem()},
		CreatedByMembershipID: memberid.ID(uuid.NewString()),
		Now:                   at,
		TaxRule:               gsttax.Sales{},
		TaxBasis:              quotationtest.Within,
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), o))
	return o
}

func seedQuotationAt(t *testing.T, repo *adapters.QuotationRepository, tid tenancy.ID, lead string, at time.Time) *quotation.Quotation {
	t.Helper()
	q, err := quotation.New(quotation.NewInput{NumberSeq: at.UnixNano(),
		ID:                    quotation.ID(uuid.NewString()),
		TenantID:              tid,
		CustomerLeadID:        quotation.CustomerLeadID(lead),
		InitialItems:          []quotation.LineItem{sampleLineItem()},
		CreatedByMembershipID: memberid.ID(uuid.NewString()),
		Now:                   at,
		TaxBasis:              quotationtest.Within,
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), q))
	return q
}

func TestOrderReader_ListOrders(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewOrderRepository(pool, tx)
	reader := adapters.NewOrderReader(pool, tx)
	tidA, tidB := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	leadX, leadY := uuid.NewString(), uuid.NewString()
	day := func(d int) time.Time { return time.Date(2026, 11, d, 10, 0, 0, 0, time.UTC) }

	o1 := seedOrderAt(t, repo, tidA, leadX, day(1))
	o2 := seedOrderAt(t, repo, tidA, leadY, day(2))
	o3 := seedOrderAt(t, repo, tidA, leadX, day(3))
	foreign := seedOrderAt(t, repo, tidB, leadX, day(2))

	list := func(tid tenancy.ID, f query.OrderListFilter, cur pagination.Cursor, limit int) []query.OrderView {
		t.Helper()
		got, err := reader.ListOrders(t.Context(), tid, f, cur, limit)
		require.NoError(t, err)
		return got
	}
	ids := func(vs []query.OrderView) []string {
		out := []string{}
		for _, v := range vs {
			out = append(out, v.ID)
		}
		return out
	}

	t.Run("newest first, tenant scoped", func(t *testing.T) { // arch-test:serial — shares one seeded tenant and one pooled connection
		got := list(tidA, query.OrderListFilter{}, pagination.Cursor{}, 50)
		require.Equal(t, []string{o3.ID().String(), o2.ID().String(), o1.ID().String()}, ids(got))
		require.NotContains(t, ids(got), foreign.ID().String())
		require.Equal(t, tidA.String(), got[0].TenantID)
		require.Len(t, got[0].Items, 1)
		require.Equal(t, "quotation_approved", got[0].State)
	})
	t.Run("other tenant sees only its own", func(t *testing.T) { // arch-test:serial — shares one seeded tenant and one pooled connection
		require.Equal(t, []string{foreign.ID().String()}, ids(list(tidB, query.OrderListFilter{}, pagination.Cursor{}, 50)))
	})
	t.Run("customer filter", func(t *testing.T) { // arch-test:serial — shares one seeded tenant and one pooled connection
		got := list(tidA, query.OrderListFilter{CustomerLeadID: leadX}, pagination.Cursor{}, 50)
		require.Equal(t, []string{o3.ID().String(), o1.ID().String()}, ids(got))
	})
	t.Run("state filter", func(t *testing.T) { // arch-test:serial — shares one seeded tenant and one pooled connection
		require.Len(t, list(tidA, query.OrderListFilter{Statuses: []string{"quotation_approved"}}, pagination.Cursor{}, 50), 3)
		require.Empty(t, list(tidA, query.OrderListFilter{Statuses: []string{"cancelled"}}, pagination.Cursor{}, 50))
	})
	t.Run("placed range is [from, to)", func(t *testing.T) { // arch-test:serial — shares one seeded tenant and one pooled connection
		from, to := day(2), day(3)
		got := list(tidA, query.OrderListFilter{PlacedFrom: &from, PlacedTo: &to}, pagination.Cursor{}, 50)
		require.Equal(t, []string{o2.ID().String()}, ids(got))
	})
	t.Run("lead scope: restricted to the visible leads, and to nothing when none", func(t *testing.T) { // arch-test:serial — shares one seeded tenant and one pooled connection
		got := list(tidA, query.OrderListFilter{RestrictToLeads: true, LeadIDs: []string{leadY}}, pagination.Cursor{}, 50)
		require.Equal(t, []string{o2.ID().String()}, ids(got))
		both := list(tidA, query.OrderListFilter{RestrictToLeads: true, LeadIDs: []string{leadX, leadY}}, pagination.Cursor{}, 50)
		require.Len(t, both, 3)
		require.Empty(t, list(tidA, query.OrderListFilter{RestrictToLeads: true, LeadIDs: nil}, pagination.Cursor{}, 50))
		// the customer filter and the scope both apply: a lead outside the scope stays out
		require.Empty(t, list(tidA, query.OrderListFilter{CustomerLeadID: leadX, RestrictToLeads: true, LeadIDs: []string{leadY}}, pagination.Cursor{}, 50))
	})
	t.Run("keyset paging walks every row once", func(t *testing.T) { // arch-test:serial — shares one seeded tenant and one pooled connection
		first := list(tidA, query.OrderListFilter{}, pagination.Cursor{}, 2)
		require.Equal(t, []string{o3.ID().String(), o2.ID().String()}, ids(first))
		last := first[1]
		rest := list(tidA, query.OrderListFilter{}, pagination.Cursor{SortValue: last.CreatedAt, ID: last.ID}, 2)
		require.Equal(t, []string{o1.ID().String()}, ids(rest))
	})
}

func TestQuotationReader_ListQuotations(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewQuotationRepository(pool, tx)
	reader := adapters.NewQuotationReader(pool, tx)
	tidA, tidB := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	leadX, leadY := uuid.NewString(), uuid.NewString()
	day := func(d int) time.Time { return time.Date(2026, 11, d, 10, 0, 0, 0, time.UTC) }

	q1 := seedQuotationAt(t, repo, tidA, leadX, day(1))
	q2 := seedQuotationAt(t, repo, tidA, leadY, day(2))
	foreign := seedQuotationAt(t, repo, tidB, leadX, day(2))

	ids := func(vs []query.QuotationView) []string {
		out := []string{}
		for _, v := range vs {
			out = append(out, v.ID)
		}
		return out
	}
	list := func(tid tenancy.ID, f query.QuotationListFilter, cur pagination.Cursor, limit int) []query.QuotationView {
		t.Helper()
		got, err := reader.ListQuotations(t.Context(), tid, f, cur, limit)
		require.NoError(t, err)
		return got
	}
	require.Equal(t, []string{q2.ID().String(), q1.ID().String()}, ids(list(tidA, query.QuotationListFilter{}, pagination.Cursor{}, 50)), "newest first")
	require.Equal(t, []string{foreign.ID().String()}, ids(list(tidB, query.QuotationListFilter{}, pagination.Cursor{}, 50)), "tenant scoped")
	require.Equal(t, []string{q1.ID().String()}, ids(list(tidA, query.QuotationListFilter{CustomerLeadID: leadX}, pagination.Cursor{}, 50)))
	require.Equal(t, []string{q2.ID().String(), q1.ID().String()}, ids(list(tidA, query.QuotationListFilter{Statuses: []string{"draft"}}, pagination.Cursor{}, 50)))
	require.Empty(t, list(tidA, query.QuotationListFilter{Statuses: []string{"approved"}}, pagination.Cursor{}, 50))
	from := day(2)
	require.Equal(t, []string{q2.ID().String()}, ids(list(tidA, query.QuotationListFilter{PlacedFrom: &from}, pagination.Cursor{}, 50)))
	require.Equal(t, []string{q1.ID().String()}, ids(list(tidA, query.QuotationListFilter{RestrictToLeads: true, LeadIDs: []string{leadX}}, pagination.Cursor{}, 50)), "lead scope")
	require.Empty(t, list(tidA, query.QuotationListFilter{RestrictToLeads: true}, pagination.Cursor{}, 50), "a scope with no lead sees nothing")
	first := list(tidA, query.QuotationListFilter{}, pagination.Cursor{}, 1)
	rest := list(tidA, query.QuotationListFilter{}, pagination.Cursor{SortValue: first[0].CreatedAt, ID: first[0].ID}, 1)
	require.Equal(t, []string{q1.ID().String()}, ids(rest), fmt.Sprint("keyset page 2"))
}

// The lead of an order is read under the caller's tenant: another company's order is not found,
// and so is one that does not exist.
func TestLeadOfOrderReader_UnderRLS(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewOrderRepository(pool, tx)
	reader := adapters.NewOrderLeadReader(pool, tx)
	mine, theirs := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	lead := uuid.NewString()
	o := seedOrderAt(t, repo, mine, lead, nowUTC())

	got, err := reader.LeadOfOrder(t.Context(), tenancy.ID(mine), o.ID().String())
	require.NoError(t, err)
	require.Equal(t, query.LeadOfOrderResult{LeadID: lead, Found: true, State: o.State().String()}, got)

	got, err = reader.LeadOfOrder(t.Context(), tenancy.ID(theirs), o.ID().String())
	require.NoError(t, err)
	require.False(t, got.Found, "another company's order is not found")

	got, err = reader.LeadOfOrder(t.Context(), tenancy.ID(mine), uuid.NewString())
	require.NoError(t, err)
	require.False(t, got.Found)
}

// The two filters that read beside the document: a quotation waiting for an approval, an order Inventory answered short.
func TestSalesReaders_NeedsApprovalAndStockShortFilters(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	repo := adapters.NewQuotationRepository(b.pool, b.tx)
	lead := uuid.NewString()
	waiting := seedQuotationAt(t, repo, b.tid, lead, nowUTC())
	seedQuotationAt(t, repo, b.tid, lead, nowUTC().Add(time.Second))
	ask, err := approval.New(approval.NewInput{
		ID: approval.ID(uuid.NewString()), TenantID: b.tid, Kind: approval.KindDiscount,
		Subject:        approval.Subject{QuotationID: waiting.ID().String(), RevisionNumber: 1, Ref: "QT-0001", CustomerLeadID: lead},
		RequestedValue: 800, LimitAtRequest: 100, Requester: b.actor, RequesterRank: 5,
		Reason: "regular customer, large order", Now: nowUTC(),
	})
	require.NoError(t, err)
	require.NoError(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return adapters.NewApprovalRepository(b.pool, b.tx).Add(ctx, ask)
	}))
	quotes, err := adapters.NewQuotationReader(b.pool, b.tx).ListQuotations(b.ctx, b.tid, query.QuotationListFilter{NeedsApproval: true}, pagination.Cursor{}, 50)
	require.NoError(t, err)
	require.Len(t, quotes, 1)
	require.Equal(t, waiting.ID().String(), quotes[0].ID)

	req := uuid.NewString()
	short := b.newOrder(lead, func(o *order.Order) error {
		if err := o.Confirm(order.ConfirmInput{Actor: b.actor, Now: nowUTC(), ReservationRequestID: req}); err != nil {
			return err
		}
		require.True(t, o.StockShort(req, []order.Shortfall{{ProductID: uuid.NewString(), RequestedQuantity: 10, AvailableQuantity: 1}}, nil, nowUTC()))
		return nil
	})
	b.newOrder(lead, b.confirmed)
	orders, err := adapters.NewOrderReader(b.pool, b.tx).ListOrders(b.ctx, b.tid, query.OrderListFilter{StockShort: true}, pagination.Cursor{}, 50)
	require.NoError(t, err)
	require.Len(t, orders, 1)
	require.Equal(t, short.ID().String(), orders[0].ID)
}
