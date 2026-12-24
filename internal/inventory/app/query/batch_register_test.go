package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

// registerReader records what the handler asked for and finds nothing, with a place to resume.
type registerReader struct {
	filter query.RegisterFilter
	limit  int
	resume *pagination.Cursor
}

func (r *registerReader) ListRegister(_ context.Context, _ tenancy.ID, f query.RegisterFilter, _ listquery.Sort, _ pagination.Cursor, limit int) (query.BatchRegisterScan, error) {
	r.filter, r.limit = f, limit
	return query.BatchRegisterScan{Resume: r.resume}, nil
}

func (r *registerReader) CountRegister(_ context.Context, _ tenancy.ID, f query.RegisterFilter, _ int) (int, error) {
	r.filter = f
	return 0, nil
}

// The business day of the tests is 2026-12-19; the default policy stops a sale one month before the printed month.
func registerNow() time.Time { return time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC) }

func day(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func TestListBatchRegisterHandler_FoldsTheStatusAndHorizonIntoExpiryBounds(t *testing.T) {
	t.Parallel()
	within := 45
	later := day(2027, 6, 30)
	for _, tc := range []struct {
		name     string
		q        query.ListBatchRegisterQuery
		status   string
		from, to *time.Time
	}{
		{name: "all asks nothing", q: query.ListBatchRegisterQuery{Status: query.RegisterStatusAll}},
		{name: "sellable starts at the first sellable day", q: query.ListBatchRegisterQuery{Status: query.RegisterStatusSellable},
			status: query.RegisterStatusSellable, from: new(day(2027, 1, 31))},
		{name: "expired ends yesterday", q: query.ListBatchRegisterQuery{Status: query.RegisterStatusExpired}, to: new(day(2026, 12, 18))},
		{name: "quarantined has no bound", q: query.ListBatchRegisterQuery{Status: query.RegisterStatusQuarantined}, status: query.RegisterStatusQuarantined},
		// 45 days on is 2027-02-02; the last printed month whose last sellable day is by then is February 2027.
		{name: "a horizon bounds the far end", q: query.ListBatchRegisterQuery{ExpiringWithinDays: &within, ExpiryTo: &later}, to: new(day(2027, 2, 28))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reader := &registerReader{}
			tc.q.TenantID, tc.q.Sort, tc.q.PageSize = tenancy.ID(uuid.NewString()), listquery.Sort{Key: "expiry", Dir: listquery.Asc}, 20

			_, err := query.NewListBatchRegisterHandler(reader, policytest.Default(), registerNow).Handle(t.Context(), tc.q)

			require.NoError(t, err)
			assert.Equal(t, tc.status, reader.filter.Status)
			assert.Equal(t, tc.from, reader.filter.ExpiryFrom)
			assert.Equal(t, tc.to, reader.filter.ExpiryTo)
			assert.Equal(t, 21, reader.limit)
		})
	}
}

func TestListBatchRegisterHandler_AShortScanStillOffersTheNextPage(t *testing.T) {
	t.Parallel()
	sort := listquery.Sort{Key: "quantity", Dir: listquery.Desc}
	resume := query.RegisterKey{ID: uuid.NewString(), QuantityOnHand: 7}.Cursor(sort)

	page, err := query.NewListBatchRegisterHandler(&registerReader{resume: &resume}, policytest.Default(), registerNow).Handle(t.Context(),
		query.ListBatchRegisterQuery{TenantID: tenancy.ID(uuid.NewString()), Sort: sort})

	require.NoError(t, err)
	assert.Empty(t, page.Items)
	assert.True(t, page.HasMore)
	assert.NotEmpty(t, page.NextCursor)
}
