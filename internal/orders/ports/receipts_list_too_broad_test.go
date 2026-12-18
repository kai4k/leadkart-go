package ports

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	tenancy "github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// emptyReader answers every receipts read with no receipts: the refusal under test is the name search's, before any read.
type emptyReader struct{}

func (emptyReader) ListReceiptsPage(context.Context, tenant.ID, query.ReceiptFilter, listquery.Sort, pagination.Cursor, int) (query.ReceiptScan, error) {
	return query.ReceiptScan{}, nil
}

// manyCustomers is a directory whose name search matches more leads than a list may filter by.
type manyCustomers struct{ query.LeadDirectory }

func (manyCustomers) SearchByName(_ context.Context, _ tenancy.ID, _ string, limit int) ([]string, error) {
	ids := make([]string, limit)
	for i := range ids {
		ids[i] = "lead-" + strconv.Itoa(i)
	}
	return ids, nil
}

// A text that names too many customers is a 400, never a 500 and never a truncated list (a text that starts many receipt numbers is no
// refusal: the walk answers a short page with more to come).
func TestOrdersHTTP_ReceiptsListRefusesANameThatMatchesTooManyCustomers(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	p := wholeCompany()
	for name, c := range map[string]struct {
		reader query.ReceiptListReader
		dir    query.LeadDirectory
		code   string
	}{
		"customers": {emptyReader{}, manyCustomers{}, "customer_query_too_broad"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := app.Application{Leads: unusedLeadSource{}, LeadTeam: noTeam{},
				Queries: app.Queries{ListReceipts: query.NewListReceiptsPageHandler(c.reader, unusedLeadSource{}, query.WithCustomers(c.dir))}}
			rec := routedAs(t, a, tid, p, http.MethodGet, "/api/v1/orders/receipts?q=sh", "")
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			var got struct {
				Error string `json:"error"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
			require.Equal(t, c.code, got.Error)
		})
	}
}

type ReceiptsReaderForTest = query.ReceiptListReader

// twoReceipts answers two receipts whatever is asked (at most the read's limit): a page of one has a next page.
type twoReceipts struct{}

func (twoReceipts) ListReceiptsPage(_ context.Context, _ tenant.ID, _ query.ReceiptFilter, _ listquery.Sort, _ pagination.Cursor, limit int) (query.ReceiptScan, error) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	rows := []query.ReceiptRow{
		{ReceiptRowView: query.ReceiptRowView{ID: uuid.NewString(), ReceivedOn: at}, CreatedAt: at, PendingSince: at},
		{ReceiptRowView: query.ReceiptRowView{ID: uuid.NewString(), ReceivedOn: at.Add(-time.Hour)}, CreatedAt: at, PendingSince: at},
	}
	return query.ReceiptScan{Rows: rows[:min(limit, len(rows))]}, nil
}

// Re-review m1 and LF-SB-2: a receipts cursor is bound to the receipts list and the tenant it was issued for.
func TestOrdersHTTP_ReceiptsListRefusesACursorOfAnotherTenantOrList(t *testing.T) {
	t.Parallel()
	mine := tenant.ID(uuid.NewString())
	a := app.Application{Leads: unusedLeadSource{}, LeadTeam: noTeam{},
		Queries: app.Queries{ListReceipts: query.NewListReceiptsPageHandler(twoReceipts{}, unusedLeadSource{})}}
	get := func(cursor string) *httptest.ResponseRecorder {
		return routedAs(t, a, mine, wholeCompany(), http.MethodGet, "/api/v1/orders/receipts?page_size=1&cursor="+cursor, "")
	}
	bindtest.ForTenant(t, pagination.ListOrdersReceipts, mine,
		func(t *testing.T) string { return bindtest.NextCursor(t, get("")) },
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{Key: "date:desc", SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		get)
}
