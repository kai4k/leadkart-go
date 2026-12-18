package ports

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	tenancy "github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// tooBroadReader answers every receipts read with the refusal the Postgres reader gives for a text that starts too
// many numbers or references.
type tooBroadReader struct{}

func (tooBroadReader) ListReceiptsPage(context.Context, tenant.ID, query.ReceiptFilter, listquery.Sort, pagination.Cursor, int) ([]query.ReceiptRow, error) {
	return nil, query.ErrReceiptSearchTooBroad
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

// noCustomers is a directory where nobody matches the typed text.
type noCustomers struct{ query.LeadDirectory }

func (noCustomers) SearchByName(context.Context, tenancy.ID, string, int) ([]string, error) {
	return nil, nil
}

// A text that names too many customers, and one that starts too many receipt numbers, are each a 400 with their own
// code, never a 500 and never a truncated list.
func TestOrdersHTTP_ReceiptsListRefusesASearchThatIsTooBroad(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	p := wholeCompany()
	for name, c := range map[string]struct {
		reader query.ReceiptListReader
		dir    query.LeadDirectory
		code   string
	}{
		"customers": {tooBroadReader{}, manyCustomers{}, "customer_query_too_broad"},
		"receipts":  {tooBroadReader{}, noCustomers{}, "search_too_broad"},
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
