package query_test

import (
	"context"
	"errors"
	"github.com/google/go-cmp/cmp"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/lifecycle"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"slices"
	"sync"
	"testing"
	"time"
)

// fixedNow is the deterministic instant query tests pass to domain
// factories per the clock-injection refactor.
var fixedNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

// ----- minimal fakes mirroring the command-side shape ----------------------

// fakeProductReader is the read model the product handlers ask; it records
// what it was asked so a test can check the filter, the date and the limit.
type fakeProductReader struct {
	mu        sync.Mutex
	views     []query.ProductView
	err       error
	gotFilter query.ProductListFilter
	gotToday  time.Time
	gotLimit  int
}

func (r *fakeProductReader) GetProduct(_ context.Context, tid tenancy.ID, id product.ID, w batch.SaleWindow) (query.ProductView, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gotToday = w.Today
	if r.err != nil {
		return query.ProductView{}, r.err
	}
	for _, v := range r.views {
		if v.ID == id.String() && v.TenantID == tid.String() {
			return v, nil
		}
	}
	return query.ProductView{}, product.ErrNotFound
}

func (r *fakeProductReader) ListProducts(_ context.Context, _ tenancy.ID, f query.ProductListFilter, w batch.SaleWindow, _ pagination.Cursor, limit int) ([]query.ProductView, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gotFilter, r.gotToday, r.gotLimit = f, w.Today, limit
	if r.err != nil {
		return nil, r.err
	}
	return r.views[:min(limit, len(r.views))], nil
}

func (r *fakeProductReader) CountProducts(_ context.Context, _ tenancy.ID, _ query.ProductListFilter, _ batch.SaleWindow, limit int) (int, error) {
	return min(limit, len(r.views)), r.err
}

func (r *fakeProductReader) CountByStatus(context.Context, tenancy.ID) (lifecycle.Counts, error) {
	if r.err != nil {
		return lifecycle.Counts{}, r.err
	}
	var c lifecycle.Counts
	for _, v := range r.views {
		if v.IsActive {
			c.Active++
		} else {
			c.Inactive++
		}
	}
	return c, nil
}

type fakeBatchRepo struct {
	mu       sync.Mutex
	batches  map[batch.ID]*batch.Batch
	getErr   error
	listPage pagination.Page[*batch.Batch]
	listErr  error
	// what the list reads were asked, for the tests that check the handler passes its arguments on.
	gotFilter   batch.ListFilter
	gotCursor   pagination.Cursor
	gotPageSize int
	gotFefoMin  time.Time
}

func newFakeBatchRepo() *fakeBatchRepo {
	return &fakeBatchRepo{batches: make(map[batch.ID]*batch.Batch)}
}

func (r *fakeBatchRepo) Add(context.Context, *batch.Batch) error                   { return nil }
func (r *fakeBatchRepo) AddMany(context.Context, tenancy.ID, []*batch.Batch) error { return nil }
func (r *fakeBatchRepo) ListIDsByNumber(context.Context, tenancy.ID, []batch.NumberKey) (map[batch.NumberKey]batch.ID, error) {
	return map[batch.NumberKey]batch.ID{}, nil
}
func (r *fakeBatchRepo) ListIDsBySourceKeys(context.Context, tenancy.ID, []string) (map[string]batch.Keyed, error) {
	return map[string]batch.Keyed{}, nil
}
func (r *fakeBatchRepo) ListIncompleteForProduct(context.Context, tenancy.ID, product.ID, time.Time) ([]*batch.Batch, error) {
	return nil, nil
}
func (r *fakeBatchRepo) GetByProductAndNumber(context.Context, tenancy.ID, product.ID, string) (*batch.Batch, error) {
	return nil, batch.ErrNotFound
}
func (r *fakeBatchRepo) UpdateByID(context.Context, tenancy.ID, batch.ID, func(*batch.Batch) (bool, error)) error {
	return nil
}

func (r *fakeBatchRepo) GetByID(_ context.Context, _ tenancy.ID, id batch.ID) (*batch.Batch, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.getErr != nil {
		return nil, r.getErr
	}
	b, ok := r.batches[id]
	if !ok {
		return nil, batch.ErrNotFound
	}
	return b, nil
}

func (r *fakeBatchRepo) ListByProductPage(_ context.Context, _ tenancy.ID, _ product.ID, f batch.ListFilter, c pagination.Cursor, n int) (pagination.Page[*batch.Batch], error) {
	r.gotFilter, r.gotCursor, r.gotPageSize = f, c, n
	if r.listErr != nil {
		return pagination.Page[*batch.Batch]{}, r.listErr
	}
	return r.listPage, nil
}

func (r *fakeBatchRepo) ListFefoForProduct(_ context.Context, _ tenancy.ID, _ product.ID, minSellable time.Time) ([]*batch.Batch, error) {
	r.gotFefoMin = minSellable
	if r.listErr != nil {
		return nil, r.listErr
	}
	return r.listPage.Items, nil
}

type fakeMovementRepo struct {
	listPage pagination.Page[*stockmovement.Movement]
	listErr  error
	gotReq   stockmovement.PageRequest
}

func (r *fakeMovementRepo) Add(context.Context, *stockmovement.Movement) error { return nil }
func (r *fakeMovementRepo) AddMany(context.Context, tenancy.ID, []*stockmovement.Movement) error {
	return nil
}
func (r *fakeMovementRepo) GetByID(context.Context, tenancy.ID, stockmovement.ID) (*stockmovement.Movement, error) {
	return nil, stockmovement.ErrNotFound
}
func (r *fakeMovementRepo) ListByBatchPage(_ context.Context, _ tenancy.ID, _ batch.ID, req stockmovement.PageRequest) (pagination.Page[*stockmovement.Movement], error) {
	r.gotReq = req
	if r.listErr != nil {
		return pagination.Page[*stockmovement.Movement]{}, r.listErr
	}
	return r.listPage, nil
}

// compile-time interface satisfaction
var (
	_ query.ProductReader      = (*fakeProductReader)(nil)
	_ batch.Repository         = (*fakeBatchRepo)(nil)
	_ stockmovement.Repository = (*fakeMovementRepo)(nil)
)

var errSentinel = errors.New("sentinel")

// ----- helpers -------------------------------------------------------------

func newTenantID(t *testing.T) tenancy.ID {
	t.Helper()
	return tenancy.ID(ids.NewV7().String())
}

// ----- GetProduct ----------------------------------------------------------

// clockAt is a clock stopped at t.
func clockAt(t time.Time) func() time.Time { return func() time.Time { return t } }

func TestGetProductHandler_HappyPath(t *testing.T) {
	t.Parallel()
	tid := newTenantID(t)
	expiry := fixedNow.AddDate(0, 1, 0)
	want := query.ProductView{
		ID: ids.NewV7().String(), TenantID: tid.String(), SKU: "GP-1",
		StockOnHand: 60, StockReserved: 15, StockAvailable: 45, EarliestExpiry: &expiry,
	}
	reader := &fakeProductReader{views: []query.ProductView{want}}

	got, err := query.NewGetProductHandler(reader, policytest.Default(), clockAt(fixedNow)).Handle(t.Context(), query.GetProductQuery{TenantID: tid, ProductID: product.ID(want.ID)})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	// The handler names the gaps: a row without the catalogue fields misses all four.
	want.MissingFields = []string{"dosage_form", "pack_size", "hsn_code", "gst_rate"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("view mismatch (-want +got):\n%s", diff)
	}
	if !reader.gotToday.Equal(time.Date(2026, 5, 24, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("expiry judged at %v, want the handler's clock %v", reader.gotToday, time.Date(2026, 5, 24, 0, 0, 0, 0, time.UTC))
	}
}

func TestGetProductHandler_NotFound(t *testing.T) {
	t.Parallel()
	h := query.NewGetProductHandler(&fakeProductReader{}, policytest.Default(), clockAt(fixedNow))
	_, err := h.Handle(t.Context(), query.GetProductQuery{ProductID: product.ID("nope")})
	if !errors.Is(err, product.ErrNotFound) {
		t.Fatalf("err: got %v want ErrNotFound", err)
	}
}

// ----- ListProductsPage ----------------------------------------------------

func TestListProductsPageHandler_PassesFilterAndClockAndAsksOneExtraRow(t *testing.T) {
	t.Parallel()
	reader := &fakeProductReader{}
	days := 30
	filter := query.ProductListFilter{Status: lifecycle.FilterInactive, Categories: []string{"cardiac"}, LowStock: true, ExpiringWithinDays: &days}

	page, err := query.NewListProductsPageHandler(reader, policytest.Default(), clockAt(fixedNow)).Handle(t.Context(), query.ListProductsPageQuery{
		TenantID: newTenantID(t), PageSize: 25, Filter: filter,
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if page.Items == nil || page.HasMore {
		t.Fatalf("empty list: items %v has_more %v; want an empty non-nil slice and no next page", page.Items, page.HasMore)
	}
	if diff := cmp.Diff(filter, reader.gotFilter); diff != "" {
		t.Fatalf("filter reached the reader changed (-want +got):\n%s", diff)
	}
	if reader.gotLimit != 26 || !reader.gotToday.Equal(time.Date(2026, 5, 24, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("limit %d today %v; want 26 (page size + 1) and %v", reader.gotLimit, reader.gotToday, time.Date(2026, 5, 24, 0, 0, 0, 0, time.UTC))
	}
}

func TestListProductsPageHandler_ExtraRowBecomesHasMore(t *testing.T) {
	t.Parallel()
	reader := &fakeProductReader{}
	for i := range 3 {
		reader.views = append(reader.views, query.ProductView{
			ID: ids.NewV7().String(), CreatedAt: fixedNow.Add(-time.Duration(i) * time.Minute),
		})
	}

	tid := newTenantID(t)
	page, err := query.NewListProductsPageHandler(reader, policytest.Default(), clockAt(fixedNow)).Handle(t.Context(), query.ListProductsPageQuery{
		TenantID: tid, PageSize: 2,
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(page.Items) != 2 || !page.HasMore || page.NextCursor == "" {
		t.Fatalf("items %d has_more %v cursor %q; want 2, true and a cursor", len(page.Items), page.HasMore, page.NextCursor)
	}
	cur, err := pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListInventoryProducts, tid), "created:desc", pagination.ValueTime)
	if err != nil {
		t.Fatalf("decode cursor: %v", err)
	}
	if cur.ID != reader.views[1].ID || !cur.SortValue.Equal(reader.views[1].CreatedAt) {
		t.Fatalf("cursor %+v does not point at the last row of the page", cur)
	}
}

// ----- GetBatch ------------------------------------------------------------

func TestGetBatchHandler_NotFound(t *testing.T) {
	t.Parallel()
	repo := newFakeBatchRepo()
	h := query.NewGetBatchHandler(repo, policytest.Default(), clockAt(fixedNow))
	_, err := h.Handle(t.Context(), query.GetBatchQuery{BatchID: batch.ID("nope")})
	if !errors.Is(err, batch.ErrNotFound) {
		t.Fatalf("err: got %v want ErrNotFound", err)
	}
}

// ----- ListBatchesByProduct ------------------------------------------------

// batchAt is a stored batch with a number and the given expiry.
func batchAt(tid tenancy.ID, pid product.ID, number string, expiry time.Time, onHand int64) *batch.Batch {
	return batch.UnmarshalFromDB(batch.Snapshot{
		ID: batch.ID(ids.NewV7().String()), TenantID: tid, ProductID: pid,
		BatchNumber: number, ExpiryDate: expiry, QuantityOnHand: onHand,
	})
}

func TestListBatchesByProductHandler_MapsTheRepoPageAndPassesTheWindowOn(t *testing.T) {
	t.Parallel()
	tid, pid := newTenantID(t), product.ID(ids.NewV7().String())
	b1 := batchAt(tid, pid, "B1", fixedNow.AddDate(1, 0, 0), 40)
	b2 := batchAt(tid, pid, "B2", fixedNow.AddDate(2, 0, 0), 10)
	repo := newFakeBatchRepo()
	repo.listPage = pagination.Page[*batch.Batch]{Items: []*batch.Batch{b1, b2}, HasMore: true, NextCursor: "next"}
	cur := pagination.Cursor{ID: "last"}

	page, err := query.NewListBatchesByProductHandler(repo, policytest.Default(), clockAt(fixedNow)).Handle(t.Context(), query.ListBatchesByProductQuery{
		TenantID: tid, ProductID: pid, Cursor: cur, PageSize: 10, IncludeExpired: true,
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(page.Items) != 2 || page.Items[0].ID != b1.ID().String() || page.Items[0].BatchNumber != "B1" || page.Items[0].QuantityOnHand != 40 ||
		page.Items[1].ID != b2.ID().String() || !page.HasMore || page.NextCursor != "next" {
		t.Fatalf("page %+v; want both batches in order, has_more and the repo's cursor", page)
	}
	wantMin := batch.SaleWindowFrom(commercepolicy.Default(), fixedNow).MinSellable
	if repo.gotPageSize != 10 || repo.gotCursor != cur || !repo.gotFilter.IncludeExpired || !repo.gotFilter.MinSellable.Equal(wantMin) {
		t.Fatalf("repo asked size %d cursor %+v filter %+v; want 10, %+v, include_expired and MinSellable %v", repo.gotPageSize, repo.gotCursor, repo.gotFilter, cur, wantMin)
	}
}

// ----- ListBatchMovementsPage ----------------------------------------------

func TestListBatchMovementsPageHandler_MapsTheRepoPageAndPassesTheRequestOn(t *testing.T) {
	t.Parallel()
	tid, bid, pid := newTenantID(t), batch.ID(ids.NewV7().String()), product.ID(ids.NewV7().String())
	m := stockmovement.UnmarshalFromDB(stockmovement.Snapshot{
		ID: stockmovement.ID(ids.NewV7().String()), BatchID: bid, ProductID: pid, TenantID: tid,
		Type: batch.MovementInbound, Quantity: 25, QuantityOnHandAfter: 125, Reason: "stock-in", OccurredAt: fixedNow,
	})
	repo := &fakeMovementRepo{listPage: pagination.Page[*stockmovement.Movement]{Items: []*stockmovement.Movement{m}, HasMore: true, NextCursor: "next"}}
	cur := pagination.Cursor{ID: "last"}

	page, err := query.NewListBatchMovementsPageHandler(repo).Handle(t.Context(), query.ListBatchMovementsPageQuery{
		TenantID: tid, BatchID: bid, Cursor: cur, PageSize: 25, Type: batch.MovementInbound,
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	want := query.MovementView{
		ID: m.ID().String(), BatchID: bid.String(), ProductID: pid.String(), TenantID: tid.String(),
		Type: string(batch.MovementInbound), Quantity: 25, QuantityOnHandAfter: 125, Reason: "stock-in",
		ActorMembershipID: m.ActorMembershipID().String(), OccurredAt: fixedNow,
	}
	if diff := cmp.Diff([]query.MovementView{want}, page.Items); diff != "" || !page.HasMore || page.NextCursor != "next" {
		t.Fatalf("page mismatch (-want +got):\n%s\nhas_more %v cursor %q", diff, page.HasMore, page.NextCursor)
	}
	if repo.gotReq.PageSize != 25 || repo.gotReq.Cursor != cur || repo.gotReq.Filter.Type != batch.MovementInbound {
		t.Fatalf("repo asked %+v; want size 25, the cursor and the inbound filter", repo.gotReq)
	}
}

func TestListBatchMovementsPageHandler_InvalidType_ReturnsErrInvalid(t *testing.T) {
	t.Parallel()
	repo := &fakeMovementRepo{}
	h := query.NewListBatchMovementsPageHandler(repo)
	_, err := h.Handle(t.Context(), query.ListBatchMovementsPageQuery{
		BatchID:  batch.ID("b"),
		PageSize: 25,
		Type:     batch.MovementType("garbage"),
	})
	if !errors.Is(err, stockmovement.ErrInvalid) {
		t.Fatalf("err: got %v want stockmovement.ErrInvalid", err)
	}
}

// ----- FefoBatches ---------------------------------------------------------

func TestFefoBatchesHandler_ReturnsTheRepoOrderAndAsksFromMinSellable(t *testing.T) {
	t.Parallel()
	tid, pid := newTenantID(t), product.ID(ids.NewV7().String())
	first := batchAt(tid, pid, "SOON", fixedNow.AddDate(0, 6, 0), 30)
	second := batchAt(tid, pid, "LATE", fixedNow.AddDate(2, 0, 0), 20)
	repo := newFakeBatchRepo()
	repo.listPage = pagination.Page[*batch.Batch]{Items: []*batch.Batch{first, second}}

	got, err := query.NewFefoBatchesHandler(repo, policytest.Default(), clockAt(fixedNow)).Handle(t.Context(), query.FefoBatchesQuery{TenantID: tid, ProductID: pid})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(got) != 2 || got[0].BatchNumber != "SOON" || got[1].BatchNumber != "LATE" || !got[0].Sellable || got[0].QuantityAvailable != 30 {
		t.Fatalf("got %+v; want SOON then LATE, both sellable with their free units", got)
	}
	if wantMin := batch.SaleWindowFrom(commercepolicy.Default(), fixedNow).MinSellable; !repo.gotFefoMin.Equal(wantMin) {
		t.Fatalf("repo asked from %v; want MinSellable %v", repo.gotFefoMin, wantMin)
	}
}

// Every handler hands its reader's error back (wrapped is fine): one case per reader.
func TestHandlers_PropagateReaderErrors(t *testing.T) {
	t.Parallel()
	tid, pol, clk := newTenantID(t), policytest.Default(), clockAt(fixedNow)
	failing := func() *fakeBatchRepo {
		r := newFakeBatchRepo()
		r.getErr, r.listErr = errSentinel, errSentinel
		return r
	}
	cases := map[string]func(context.Context) error{
		"get product": func(ctx context.Context) error {
			_, err := query.NewGetProductHandler(&fakeProductReader{err: errSentinel}, pol, clk).Handle(ctx, query.GetProductQuery{ProductID: "any"})
			return err
		},
		"list products": func(ctx context.Context) error {
			_, err := query.NewListProductsPageHandler(&fakeProductReader{err: errSentinel}, pol, clk).Handle(ctx, query.ListProductsPageQuery{TenantID: tid, PageSize: 25})
			return err
		},
		"get batch": func(ctx context.Context) error {
			_, err := query.NewGetBatchHandler(failing(), pol, clk).Handle(ctx, query.GetBatchQuery{BatchID: "any"})
			return err
		},
		"list batches": func(ctx context.Context) error {
			_, err := query.NewListBatchesByProductHandler(failing(), pol, clk).Handle(ctx, query.ListBatchesByProductQuery{ProductID: "p", PageSize: 10})
			return err
		},
		"list movements": func(ctx context.Context) error {
			_, err := query.NewListBatchMovementsPageHandler(&fakeMovementRepo{listErr: errSentinel}).Handle(ctx, query.ListBatchMovementsPageQuery{BatchID: "b", PageSize: 25})
			return err
		},
		"fefo batches": func(ctx context.Context) error {
			_, err := query.NewFefoBatchesHandler(failing(), pol, clk).Handle(ctx, query.FefoBatchesQuery{TenantID: tid, ProductID: "p"})
			return err
		},
		"list categories": func(ctx context.Context) error {
			_, err := query.NewListProductCategoriesHandler(fakeCategoryReader{err: errSentinel}).Handle(ctx, query.ListProductCategoriesQuery{})
			return err
		},
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := run(t.Context()); !errors.Is(err, errSentinel) {
				t.Fatalf("err: got %v want errSentinel propagated", err)
			}
		})
	}
}

// ----- ListProductCategories -------------------------------------------------

type fakeCategoryReader struct {
	out []query.ProductCategoryView
	err error
}

func (f fakeCategoryReader) ListProductCategories(context.Context) ([]query.ProductCategoryView, error) {
	return f.out, f.err
}

func TestListProductCategoriesHandler_ReturnsTheReferenceList(t *testing.T) {
	t.Parallel()
	want := []query.ProductCategoryView{{Category: "General"}, {Category: "Nutraceuticals"}}
	got, err := query.NewListProductCategoriesHandler(fakeCategoryReader{out: want}).Handle(t.Context(), query.ListProductCategoriesQuery{})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// A batch read carries the reserved quantity next to on hand, so a screen can
// show what can really be sold or adjusted.
func TestGetBatchHandler_CarriesQuantityReserved(t *testing.T) {
	t.Parallel()
	repo := newFakeBatchRepo()
	tid := newTenantID(t)
	id := batch.ID(ids.NewV7().String())
	repo.batches[id] = batch.UnmarshalFromDB(batch.Snapshot{
		ID: id, TenantID: tid, ProductID: product.ID(ids.NewV7().String()),
		QuantityOnHand: 40, QuantityReserved: 15,
	})

	got, err := query.NewGetBatchHandler(repo, policytest.Default(), clockAt(fixedNow)).Handle(t.Context(), query.GetBatchQuery{TenantID: tid, BatchID: id})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got.QuantityOnHand != 40 || got.QuantityReserved != 15 {
		t.Fatalf("on hand %d reserved %d; want 40 and 15", got.QuantityOnHand, got.QuantityReserved)
	}
}

// ----- order hold expiry ----------------------------------------------------

type fakeHeldStock struct {
	n        int64
	err      error
	gotToday time.Time
	gotRef   string
}

func (f *fakeHeldStock) CountExpiredBatchesHeldByOrder(_ context.Context, _ tenancy.ID, ref string, today time.Time) (int64, error) {
	f.gotToday, f.gotRef = today, ref
	return f.n, f.err
}

// The question is judged on the company business day, not the UTC day: 18:30 UTC is
// already the next day at the default offset, which is what flips a month-end batch.
func TestOrderHoldExpiry_JudgesOnTheBusinessDay(t *testing.T) {
	t.Parallel()
	reader := &fakeHeldStock{n: 1}
	h := query.NewOrderHoldExpiryHandler(reader, policytest.Default(), clockAt(time.Date(2027, 2, 28, 18, 30, 0, 0, time.UTC)))

	got, err := h.Handle(t.Context(), query.OrderHoldExpiryQuery{TenantID: "t", OrderID: "order-1"})

	if err != nil || !got {
		t.Fatalf("got %v, %v; want true, nil", got, err)
	}
	if want := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC); !reader.gotToday.Equal(want) {
		t.Fatalf("asked for %v; want the business day %v", reader.gotToday, want)
	}
	if reader.gotRef != "order-1" {
		t.Fatalf("asked about %q", reader.gotRef)
	}
}

func TestOrderHoldExpiry_NothingExpiredAndErrors(t *testing.T) {
	t.Parallel()
	if got, err := query.NewOrderHoldExpiryHandler(&fakeHeldStock{}, policytest.Default(), clockAt(fixedNow)).Handle(t.Context(), query.OrderHoldExpiryQuery{TenantID: "t", OrderID: "o"}); err != nil || got {
		t.Fatalf("no expired batch: got %v, %v; want false, nil", got, err)
	}
	boom := errors.New("db down")
	if _, err := query.NewOrderHoldExpiryHandler(&fakeHeldStock{err: boom}, policytest.Default(), clockAt(fixedNow)).Handle(t.Context(), query.OrderHoldExpiryQuery{TenantID: "t", OrderID: "o"}); !errors.Is(err, boom) {
		t.Fatalf("reader error lost: %v", err)
	}
	if _, err := query.NewOrderHoldExpiryHandler(&fakeHeldStock{}, policytest.Default(), clockAt(fixedNow)).Handle(t.Context(), query.OrderHoldExpiryQuery{OrderID: "o"}); err == nil {
		t.Fatal("tenant required")
	}
	if _, err := query.NewOrderHoldExpiryHandler(&fakeHeldStock{}, policytest.Default(), clockAt(fixedNow)).Handle(t.Context(), query.OrderHoldExpiryQuery{TenantID: "t"}); err == nil {
		t.Fatal("order required")
	}
}

// ----- order hold MRP -------------------------------------------------------

type fakeHeldMRP struct {
	batch  *query.HeldGap
	err    error
	gotRef string
}

func (f *fakeHeldMRP) FirstHeldBatchMissingForInvoice(_ context.Context, _ tenancy.ID, ref string) (query.HeldGap, bool, error) {
	f.gotRef = ref
	if f.batch == nil {
		return query.HeldGap{}, false, f.err
	}
	return *f.batch, true, f.err
}

// Ruling 9 and owner 2026-12-14: the invoice asks for a held batch without an MRP or a batch number; the
// reader's answer (the batch and the field it misses) is passed on.
func TestOrderHoldInvoiceGap_NamesTheHeldBatchAndTheFieldItMisses(t *testing.T) {
	t.Parallel()
	reader := &fakeHeldMRP{batch: &query.HeldGap{Batch: query.BatchRef{ID: "b1", Number: "NB24"}, Field: "batch_number"}}
	got, err := query.NewOrderHoldInvoiceGapHandler(reader).Handle(t.Context(), query.OrderHoldInvoiceGapQuery{TenantID: "t", OrderID: "order-1"})
	if err != nil || got != (query.HeldInvoiceGap{Batch: query.BatchRef{ID: "b1", Number: "NB24"}, Field: "batch_number", Found: true}) || reader.gotRef != "order-1" {
		t.Fatalf("got %+v %v (asked %q); want NB24 for order-1", got, err, reader.gotRef)
	}
	if got, err := query.NewOrderHoldInvoiceGapHandler(&fakeHeldMRP{}).Handle(t.Context(), query.OrderHoldInvoiceGapQuery{TenantID: "t", OrderID: "o"}); err != nil || got.Found {
		t.Fatalf("every held batch has an MRP: got %+v, %v", got, err)
	}
	boom := errors.New("db down")
	if _, err := query.NewOrderHoldInvoiceGapHandler(&fakeHeldMRP{err: boom}).Handle(t.Context(), query.OrderHoldInvoiceGapQuery{TenantID: "t", OrderID: "o"}); !errors.Is(err, boom) {
		t.Fatalf("reader error lost: %v", err)
	}
	for _, q := range []query.OrderHoldInvoiceGapQuery{{OrderID: "o"}, {TenantID: "t"}} {
		if _, err := query.NewOrderHoldInvoiceGapHandler(&fakeHeldMRP{}).Handle(t.Context(), q); err == nil {
			t.Fatalf("%+v: tenant and order required", q)
		}
	}
}

func (r *fakeBatchRepo) ListIDsByPendingMakerKeys(context.Context, tenancy.ID, []string) (map[string][]batch.ID, error) {
	return map[string][]batch.ID{}, nil
}
func (r *fakeBatchRepo) ListPendingMakerKeys(context.Context, tenancy.ID, []batch.ID) ([]string, error) {
	return nil, nil
}
func (r *fakeBatchRepo) UpdateByIDs(context.Context, tenancy.ID, []batch.ID, func(*batch.Batch) (bool, error)) error {
	return nil
}

// A batch without its number is never sellable, whatever its expiry: its free units are unsellable.
func TestGetBatchHandler_ABatchWithoutItsNumberIsNotSellable(t *testing.T) {
	t.Parallel()
	repo := newFakeBatchRepo()
	tid := newTenantID(t)
	id := batch.ID(ids.NewV7().String())
	repo.batches[id] = batch.UnmarshalFromDB(batch.Snapshot{
		ID: id, TenantID: tid, ProductID: product.ID(ids.NewV7().String()),
		ExpiryDate: time.Date(2029, 1, 31, 0, 0, 0, 0, time.UTC), QuantityOnHand: 40,
	})

	got, err := query.NewGetBatchHandler(repo, policytest.Default(), clockAt(fixedNow)).Handle(t.Context(), query.GetBatchQuery{TenantID: tid, BatchID: id})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got.Sellable || got.QuantityAvailable != 0 || got.QuantityUnsellable != 40 {
		t.Fatalf("sellable %v available %d unsellable %d; want false, 0, 40", got.Sellable, got.QuantityAvailable, got.QuantityUnsellable)
	}
	if !slices.Contains(got.MissingFields, batch.FieldBatchNumber) {
		t.Fatalf("missing %v; want batch_number", got.MissingFields)
	}
}

// An imported batch is named by its source key when it has no number (review M-2), and its uncounted
// opening stock is read beside the gap it opens (review I-1).
func TestGetBatchHandler_AnImportedBatchCarriesItsSourceKeyAndUncountedStock(t *testing.T) {
	t.Parallel()
	repo := newFakeBatchRepo()
	tid := newTenantID(t)
	id := batch.ID(ids.NewV7().String())
	repo.batches[id] = batch.UnmarshalFromDB(batch.Snapshot{
		ID: id, TenantID: tid, ProductID: product.ID(ids.NewV7().String()),
		Origin:              bulkimport.Origin{ImportID: ids.NewV7(), SourceKey: "P0001||2029-01|120.5"},
		OpeningStockPending: "196.9",
	})

	got, err := query.NewGetBatchHandler(repo, policytest.Default(), clockAt(fixedNow)).Handle(t.Context(), query.GetBatchQuery{TenantID: tid, BatchID: id})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got.SourceKey != "P0001||2029-01|120.5" || got.OpeningStockPending != "196.9" {
		t.Fatalf("source key %q, opening stock pending %q", got.SourceKey, got.OpeningStockPending)
	}
	if !slices.Contains(got.MissingFields, batch.FieldOpeningStock) {
		t.Fatalf("missing %v; want opening_stock", got.MissingFields)
	}
}

func (f *fakeProductReader) ListProductsSorted(context.Context, tenancy.ID, query.ProductListFilter, batch.SaleWindow, listquery.Sort, pagination.Cursor, int) (query.ProductScan, error) {
	return query.ProductScan{}, nil
}
