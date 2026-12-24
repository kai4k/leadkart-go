package query_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote/creditnotetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

// RW2-1 + PUR-I26: a quotation carries its totals, worked out by the one rule the order and the invoice
// use (common/gsttax: each head per line, rounded half up) on the revision's frozen place of supply,
// so the quote a customer accepts shows the number the order and the invoice will carry.
func TestQuotationView_CarriesTheOrdersTotals(t *testing.T) {
	t.Parallel()
	items := []quotation.LineItem{
		// 3 x 333 = 999 at 18%: within the state 89.91 per head -> 90 + 90
		{ProductID: "0190a000-0000-7000-8000-0000000000p1", SKU: "A", Description: "a", Quantity: 3, UnitMrpPaise: 400, UnitSalePaise: 333, GstRateBps: 1800, HSN: "30049099"},
		// 1 x 1001 at 5%: 25.025 per head -> 25 + 25
		{ProductID: "0190a000-0000-7000-8000-0000000000p2", SKU: "B", Description: "b", Quantity: 1, UnitMrpPaise: 1100, UnitSalePaise: 1001, GstRateBps: 500},
	}
	basis := quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29"}
	q, err := quotation.New(quotation.NewInput{
		ID: "0190a000-0000-7000-8000-0000000000q1", TenantID: scopeTenant, CustomerLeadID: "0190a000-0000-7000-8000-0000000000a1",
		InitialItems: items, CreatedByMembershipID: scopeMe, Now: time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC), NumberSeq: 1,
		TaxBasis: basis,
	})
	require.NoError(t, err)
	v, err := query.QuotationViewOf(q)
	require.NoError(t, err)
	require.Equal(t, int64(2000), v.SubtotalPaise)
	require.Equal(t, int64(230), v.TaxPaise, "(90 + 90) + (25 + 25): each head per line")
	require.Equal(t, int64(2230), v.GrandTotalPaise)
	require.Equal(t, query.TaxView{CompanyState: "29", PlaceOfSupply: "29", CGSTPaise: 115, SGSTPaise: 115}, v.Tax)
	require.Equal(t, "30049099", v.Items[0].HSN)
	tot, err := quotation.ComputeTotals(items, basis, gsttax.Sales{})
	require.NoError(t, err)
	require.Equal(t, [3]int64{v.SubtotalPaise, v.TaxPaise, v.GrandTotalPaise}, [3]int64{tot.SubtotalPaise, tot.TaxPaise(), tot.GrandTotalPaise}, "the view and the order's rule agree")
}

const (
	scopeMe     = "0190a000-0000-7000-8000-00000000000a"
	scopeReport = "0190a000-0000-7000-8000-00000000000b"
	scopePeer   = "0190a000-0000-7000-8000-00000000000c"
	scopeTenant = "0190a000-0000-7000-8000-0000000000ff"
)

// leadsFake is a query.LeadSource over lead -> assignee.
type leadsFake struct {
	assignee map[string]string
	err      error
}

// The fake is read-only after construction, so parallel subtests may share one instance.
func (f *leadsFake) LeadIDsAssignedTo(_ context.Context, _ tenancy.ID, members []string) ([]string, error) {
	var out []string
	for lead, a := range f.assignee {
		if slices.Contains(members, a) {
			out = append(out, lead)
		}
	}
	slices.Sort(out)
	return out, f.err
}

func (f *leadsFake) AssigneeOf(_ context.Context, _ tenancy.ID, lead string) (string, bool, error) {
	a, found := f.assignee[lead]
	return a, found, f.err
}

type teamFake struct{ under map[string][]string }

func (f teamFake) Subtree(_ context.Context, _ tenancy.ID, id string) ([]hierarchy.Node, error) {
	out := make([]hierarchy.Node, 0, len(f.under[id]))
	for _, m := range f.under[id] {
		out = append(out, hierarchy.Node{ID: m})
	}
	return out, nil
}

func scopeOf(t *testing.T, in leadscope.Input) leadscope.Scope {
	t.Helper()
	nodes, err := teamFake{under: map[string][]string{scopeMe: {scopeMe, scopeReport}}}.Subtree(t.Context(), scopeTenant, in.TeamRoot())
	require.NoError(t, err)
	s := leadscope.Resolve(in, nodes)
	return s
}

func TestListOrdersPageHandler_ScopeNarrowsToVisibleLeads(t *testing.T) {
	t.Parallel()
	leads := &leadsFake{assignee: map[string]string{"l-me": scopeMe, "l-report": scopeReport, "l-peer": scopePeer}}
	for name, tc := range map[string]struct {
		scope        leadscope.Scope
		wantRestrict bool
		wantLeads    []string
	}{
		"own":  {scopeOf(t, leadscope.Input{MembershipID: scopeMe}), true, []string{"l-me"}},
		"team": {scopeOf(t, leadscope.Input{MembershipID: scopeMe, Team: true}), true, []string{"l-me", "l-report"}},
		"all":  {scopeOf(t, leadscope.Input{MembershipID: scopeMe, All: true}), false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &fakeOrderReader{rows: orderViews(1)}
			_, err := query.NewListOrdersPageHandler(r, leads).Handle(t.Context(), query.ListOrdersPageQuery{TenantID: scopeTenant, Scope: tc.scope})
			require.NoError(t, err)
			require.Equal(t, tc.wantRestrict, r.gotF.RestrictToLeads)
			require.Equal(t, tc.wantLeads, r.gotF.LeadIDs)
		})
	}
}

func TestListOrdersPageHandler_ScopeWithNoVisibleLeadsAnswersEmptyWithoutReading(t *testing.T) {
	t.Parallel()
	r := &fakeOrderReader{rows: orderViews(2)}
	leads := &leadsFake{assignee: map[string]string{"l-peer": scopePeer}}
	// zero Scope (never resolved) and a member with no leads both see nothing
	for name, scope := range map[string]leadscope.Scope{"zero": {}, "no leads": scopeOf(t, leadscope.Input{MembershipID: scopeMe})} {
		page, err := query.NewListOrdersPageHandler(r, leads).Handle(t.Context(), query.ListOrdersPageQuery{TenantID: scopeTenant, Scope: scope})
		require.NoError(t, err, name)
		require.NotNil(t, page.Items, name)
		require.Empty(t, page.Items, name)
		require.False(t, page.HasMore, name)
	}
	require.Zero(t, r.gotLim, "the reader must not run when no lead is visible")
}

func TestListOrdersPageHandler_LeadSourceErrorFails(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	_, err := query.NewListOrdersPageHandler(&fakeOrderReader{}, &leadsFake{err: boom}).Handle(t.Context(),
		query.ListOrdersPageQuery{TenantID: scopeTenant, Scope: scopeOf(t, leadscope.Input{MembershipID: scopeMe})})
	require.ErrorIs(t, err, boom)
}

// Review G4 M-14 (ADR 0076 F3), reworked by final M-8: every scoped list records the number the
// owner-column build waits on (lead ids bound) and its duration as two histograms, so the trigger of
// the deferred plan can fire without a log line per page of every rep. At most a Debug line is
// written (members in scope, lead ids bound, duration). A whole-company list binds no ids and records
// nothing.
func TestScopedLists_RecordTheMeasuredTrigger(t *testing.T) {
	t.Parallel()
	leads := &leadsFake{assignee: map[string]string{"l-me": scopeMe, "l-report": scopeReport, "l-peer": scopePeer}}
	team := scopeOf(t, leadscope.Input{MembershipID: scopeMe, Team: true})
	for name, run := range map[string]func(query.Option, leadscope.Scope) error{
		"orders": func(opt query.Option, s leadscope.Scope) error {
			_, err := query.NewListOrdersPageHandler(&fakeOrderReader{rows: orderViews(1)}, leads, opt).
				Handle(t.Context(), query.ListOrdersPageQuery{TenantID: scopeTenant, Scope: s})
			return err
		},
		"quotations": func(opt query.Option, s leadscope.Scope) error {
			_, err := query.NewListQuotationsPageHandler(&fakeQuotationReader{}, leads, opt).
				Handle(t.Context(), query.ListQuotationsPageQuery{TenantID: scopeTenant, Scope: s})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reader := sdkmetric.NewManualReader()
			mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
			t.Cleanup(func() { require.NoError(t, mp.Shutdown(t.Context())) })
			logs := &bytes.Buffer{}
			opt := query.WithListMeasure(mp.Meter("test"), slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

			require.NoError(t, run(opt, team))
			got := collectScopedListMetrics(t, reader, name)
			require.Equal(t, scopedListMetrics{lists: 1, leadIDs: 2, durations: 1}, got, "one list that bound the two lead ids of this scope")
			var rec map[string]any
			require.NoError(t, json.Unmarshal(logs.Bytes(), &rec), "exactly one record: %s", logs.String())
			require.Equal(t, "DEBUG", rec["level"], "never INFO: that is a line per page of every rep")
			require.EqualValues(t, 2, rec["members_in_scope"])
			require.EqualValues(t, 2, rec["lead_ids_bound"])

			logs.Reset()
			require.NoError(t, run(opt, leadscope.All()))
			require.Equal(t, got, collectScopedListMetrics(t, reader, name), "a whole-company list binds no lead ids and records nothing more")
			require.Empty(t, logs.String())
		})
	}
}

// scopedListMetrics is what the two histograms of one list hold: how many lists bound lead ids and
// how many ids in all, and how many durations were recorded.
type scopedListMetrics struct {
	lists, leadIDs uint64
	durations      uint64
}

func collectScopedListMetrics(t *testing.T, reader sdkmetric.Reader, list string) scopedListMetrics {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	var out scopedListMetrics
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Histogram[int64]:
				for _, dp := range data.DataPoints {
					if v, ok := dp.Attributes.Value("list"); ok && v.AsString() == list && m.Name == "leadkart.orders.scoped_list.lead_ids_bound" {
						out.lists += dp.Count
						out.leadIDs += uint64(dp.Sum) //nolint:gosec // a count of ids, never negative
					}
				}
			case metricdata.Histogram[float64]:
				for _, dp := range data.DataPoints {
					if v, ok := dp.Attributes.Value("list"); ok && v.AsString() == list && m.Name == "leadkart.orders.scoped_list.duration" {
						out.durations += dp.Count
					}
				}
			}
		}
	}
	return out
}

func TestListQuotationsPageHandler_ScopeNarrowsToVisibleLeads(t *testing.T) {
	t.Parallel()
	leads := &leadsFake{assignee: map[string]string{"l-me": scopeMe, "l-peer": scopePeer}}
	r := &fakeQuotationReader{}
	_, err := query.NewListQuotationsPageHandler(r, leads).Handle(t.Context(), query.ListQuotationsPageQuery{
		TenantID: scopeTenant, Scope: scopeOf(t, leadscope.Input{MembershipID: scopeMe})})
	require.NoError(t, err)
	require.True(t, r.gotF.RestrictToLeads)
	require.Equal(t, []string{"l-me"}, r.gotF.LeadIDs)
}

func scopeItems() []quotation.LineItem {
	return []quotation.LineItem{{ProductID: "p", SKU: "S", Description: "d", Quantity: 1, UnitMrpPaise: 100, UnitSalePaise: 100, GstRateBps: 500}}
}

func newScopedOrder(t *testing.T, lead string) (*ordertest.FakeRepository, order.ID) {
	t.Helper()
	repo := ordertest.NewFakeRepository()
	o, err := order.New(order.NewInput{NumberSeq: 1042,
		ID: "0190a000-0000-7000-8000-0000000000e1", TenantID: scopeTenant,
		ApprovedQuotationID: "0190a000-0000-7000-8000-0000000000d1", CustomerLeadID: quotation.CustomerLeadID(lead),
		ConfirmedItems:        scopeItems(),
		CreatedByMembershipID: scopeMe, Now: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within,
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), o))
	return repo, o.ID()
}
func TestGetOrderHandler_OutOfScopeIsNotFound(t *testing.T) {
	t.Parallel()
	lead := "0190a000-0000-7000-8000-0000000000a1"
	repo, id := newScopedOrder(t, lead)
	leads := &leadsFake{assignee: map[string]string{lead: scopeReport}}
	h := query.NewGetOrderHandler(repo, leads)
	for name, tc := range map[string]struct {
		scope leadscope.Scope
		want  bool
	}{
		"all sees it":                              {scopeOf(t, leadscope.Input{MembershipID: scopePeer, All: true}), true},
		"the team lead sees a report":              {scopeOf(t, leadscope.Input{MembershipID: scopeMe, Team: true}), true},
		"a peer does not":                          {scopeOf(t, leadscope.Input{MembershipID: scopePeer}), false},
		"the lead's own assignee does":             {scopeOf(t, leadscope.Input{MembershipID: scopeReport}), true},
		"a team lead without that member does not": {scopeOf(t, leadscope.Input{MembershipID: scopePeer, Team: true}), false},
		"the zero scope does not":                  {leadscope.Scope{}, false},
	} {
		v, err := h.Handle(t.Context(), query.GetOrderQuery{TenantID: scopeTenant, OrderID: id, Scope: tc.scope})
		if tc.want {
			require.NoError(t, err, name)
			require.Equal(t, string(id), v.ID, name)
		} else {
			require.ErrorIs(t, err, query.ErrOrderNotFound, name)
		}
	}
}

func TestGetQuotationHandler_OutOfScopeIsNotFound(t *testing.T) {
	t.Parallel()
	lead := "0190a000-0000-7000-8000-0000000000a1"
	repo := quotationtest.NewFakeRepository()
	q, err := quotation.New(quotation.NewInput{NumberSeq: 935,
		ID: "0190a000-0000-7000-8000-0000000000d1", TenantID: scopeTenant, CustomerLeadID: quotation.CustomerLeadID(lead),
		InitialItems:          scopeItems(),
		CreatedByMembershipID: scopeMe, Now: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), TaxBasis: quotationtest.Within,
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), q))
	leads := &leadsFake{assignee: map[string]string{lead: scopeMe}}
	h := query.NewGetQuotationHandler(repo, leads)

	_, err = h.Handle(t.Context(), query.GetQuotationQuery{TenantID: scopeTenant, QuotationID: q.ID(), Scope: scopeOf(t, leadscope.Input{MembershipID: scopeMe})})
	require.NoError(t, err)
	_, err = h.Handle(t.Context(), query.GetQuotationQuery{TenantID: scopeTenant, QuotationID: q.ID(), Scope: scopeOf(t, leadscope.Input{MembershipID: scopePeer})})
	require.ErrorIs(t, err, query.ErrQuotationNotFound)
}

// An order's sub-resources (invoice, payments) follow the order's lead scope: out of scope
// is ErrOrderNotFound, the same answer as an order that does not exist (ADR 0075).
func TestOrderSubResourceReads_FollowTheOrderLeadScope(t *testing.T) {
	t.Parallel()
	lead := "0190a000-0000-7000-8000-0000000000a1"
	repo, id := newScopedOrder(t, lead)
	leads := &leadsFake{assignee: map[string]string{lead: scopeReport}}
	inScope := scopeOf(t, leadscope.Input{MembershipID: scopeReport})
	outOfScope := scopeOf(t, leadscope.Input{MembershipID: scopePeer})
	ctx := t.Context()

	invoices := query.NewGetInvoiceByOrderHandler(repo, invoicetest.NewFakeRepository(), creditnotetest.NewFakeRepository(), leads)
	payments := query.NewListPaymentsByOrderHandler(repo, paymenttest.NewFakeRepository(), leads)

	// in scope: the order is visible, so the answer is the sub-resource's own (no invoice yet)
	_, err := invoices.Handle(ctx, query.GetInvoiceByOrderQuery{TenantID: scopeTenant, OrderID: id, Scope: inScope})
	require.ErrorIs(t, err, query.ErrInvoiceNotFound)
	ps, err := payments.Handle(ctx, query.ListPaymentsByOrderQuery{TenantID: scopeTenant, OrderID: id, Scope: inScope})
	require.NoError(t, err)
	require.Empty(t, ps)

	for name, scope := range map[string]leadscope.Scope{"peer": outOfScope, "zero": {}} {
		_, err = invoices.Handle(ctx, query.GetInvoiceByOrderQuery{TenantID: scopeTenant, OrderID: id, Scope: scope})
		require.ErrorIs(t, err, query.ErrOrderNotFound, name)
		_, err = payments.Handle(ctx, query.ListPaymentsByOrderQuery{TenantID: scopeTenant, OrderID: id, Scope: scope})
		require.ErrorIs(t, err, query.ErrOrderNotFound, name)
	}

	// an order that does not exist answers the same as one out of scope
	_, err = payments.Handle(ctx, query.ListPaymentsByOrderQuery{TenantID: scopeTenant, OrderID: "0190a000-0000-7000-8000-0000000000ee", Scope: inScope})
	require.ErrorIs(t, err, query.ErrOrderNotFound)
}

// stockRead confirms a new order at askedAt, applies answer to it and returns its single read at a given time.
func stockRead(t *testing.T, askedAt time.Time, answer func(o *order.Order, requestID string)) func(at time.Time) *query.OrderView {
	t.Helper()
	lead := "0190a000-0000-7000-8000-0000000000b1"
	repo, id := newScopedOrder(t, lead)
	leads := &leadsFake{assignee: map[string]string{lead: scopeMe}}
	request := ids.NewV7().String()
	require.NoError(t, repo.UpdateByID(t.Context(), scopeTenant, id, func(o *order.Order) (bool, error) {
		token := order.TokenRef{Kind: order.TokenReceipt, ID: ids.NewV7().String()}
		if err := o.RecordToken(token, scopeMe, askedAt); err != nil {
			return false, err
		}
		if err := o.Confirm(order.ConfirmInput{Actor: scopeMe, Now: askedAt, ReservationRequestID: request}); err != nil {
			return false, err
		}
		answer(o, request)
		return true, nil
	}))
	all := scopeOf(t, leadscope.Input{MembershipID: scopeMe, All: true})
	return func(at time.Time) *query.OrderView {
		v, err := query.NewGetOrderHandler(repo, leads, query.WithClock(func() time.Time { return at })).
			Handle(t.Context(), query.GetOrderQuery{TenantID: scopeTenant, OrderID: id, Scope: all})
		require.NoError(t, err)
		return v
	}
}

// Sales rules W1: a short order's read says which of its own lines are short and by how much, and the batch Inventory
// named; it does not stall (Inventory has answered).
func TestOrderRead_StockShortNamesTheLines(t *testing.T) {
	t.Parallel()
	askedAt := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	var product string
	read := stockRead(t, askedAt, func(o *order.Order, requestID string) {
		product = o.ConfirmedItems()[0].ProductID
		require.True(t, o.StockShort(requestID, []order.Shortfall{{ProductID: product, RequestedQuantity: 10, AvailableQuantity: 4}},
			&order.StockGap{BatchID: "b-1", BatchNumber: "B7", Field: "mrp"}, askedAt))
	})

	v := read(askedAt.Add(time.Hour))
	require.Equal(t, "short", v.StockState)
	require.NotNil(t, v.Stock)
	require.Equal(t, "short", v.Stock.State)
	require.Equal(t, &askedAt, v.Stock.RequestedAt)
	require.False(t, v.Stock.Stalled)
	require.Equal(t, []query.StockShortfallView{{
		ProductID: product, SKU: v.Items[0].SKU, Description: v.Items[0].Description, RequestedQuantity: 10, AvailableQuantity: 4,
	}}, v.Stock.Shortfalls)
	require.Equal(t, &query.StockGapView{BatchID: "b-1", BatchNumber: "B7", Field: "mrp"}, v.Stock.Gap)
}

// An order whose reservation Inventory has not answered reads stalled once the wait passes messaging.SagaStallAfter.
func TestOrderRead_AwaitingStockStalls(t *testing.T) {
	t.Parallel()
	askedAt := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	read := stockRead(t, askedAt, func(*order.Order, string) {})

	fresh := read(askedAt.Add(time.Minute)).Stock
	require.Equal(t, "awaiting", fresh.State)
	require.False(t, fresh.Stalled)
	require.Empty(t, fresh.Shortfalls)
	require.NotNil(t, fresh.Shortfalls)

	require.True(t, read(askedAt.Add(max(6*time.Minute, messaging.SagaStallAfter))).Stock.Stalled)
}
