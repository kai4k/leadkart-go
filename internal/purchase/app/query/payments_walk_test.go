package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// scanned answers a fixed scan: what a walk that stopped at its budget gives.
type scanned struct{ scan query.PaymentScan }

func (scanned) SupplierIDsByName(context.Context, tenant.ID, string, int) ([]string, error) {
	return nil, nil
}

func (s scanned) ListPage(context.Context, tenant.ID, query.PaymentFilter, listquery.Sort, pagination.Cursor, int) (query.PaymentScan, error) {
	return s.scan, nil
}

// A walk that spent its scan budget before the page filled is a short page, even an empty one, that says there is more and whose cursor
// stands on the last key the walk scanned: the client asks again from there.
const walkTenant = tenant.ID("0193a1b2-0000-7000-8000-0000000000aa")

func TestListPayments_AShortPageResumesAfterTheLastKeyScanned(t *testing.T) {
	t.Parallel()
	sort := listquery.Sort{Key: "date", Dir: listquery.Desc}
	resume := &query.PaymentRow{ID: "0197f000-0000-7000-8000-000000000009", PaidOn: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)}
	page, err := query.NewListPaymentsHandler(scanned{query.PaymentScan{Resume: resume}}).Handle(t.Context(), query.ListPaymentsQuery{TenantID: walkTenant, Sort: sort, PageSize: 50})
	require.NoError(t, err)
	require.Empty(t, page.Items)
	require.True(t, page.HasMore)
	cur := bindtest.OpensFor(t, page.NextCursor, pagination.BindTenant(pagination.ListPurchasePayments, walkTenant), sort.String(), pagination.ValueTime)
	require.Equal(t, resume.ID, cur.ID)
	require.True(t, cur.SortValue.Equal(resume.PaidOn))
}
