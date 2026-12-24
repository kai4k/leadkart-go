package ports

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

func TestInvoiceListParams(t *testing.T) {
	t.Parallel()
	parse := func(raw string) (query.InvoiceListFilter, error) {
		q, err := url.ParseQuery(raw)
		require.NoError(t, err)
		return ParseInvoiceListFilter(q)
	}

	f, err := parse("")
	require.NoError(t, err)
	require.Equal(t, query.InvoiceListFilter{Sort: listquery.Sort{Key: "issued_at", Dir: listquery.Desc}}, f)

	f, err = parse("number=47")
	require.NoError(t, err)
	require.Equal(t, int64(47), f.NumberSeq)
	require.Empty(t, f.Number)

	f, err = parse("number=%20inv/26-27/00047%20")
	require.NoError(t, err)
	require.Equal(t, "INV/26-27/00047", f.Number)
	require.Zero(t, f.NumberSeq)

	f, err = parse("customer=%20Asha%20&customer_lead_id=0190A000-0000-7000-8000-0000000000AB&status=overdue&issued_from=2026-04-01&issued_to=2026-04-30&sort=issued_at:asc")
	require.NoError(t, err)
	require.Equal(t, "Asha", f.CustomerText)
	require.Equal(t, "0190a000-0000-7000-8000-0000000000ab", f.CustomerLeadID)
	require.Equal(t, query.InvoiceOverdue, f.Status)
	require.Equal(t, "2026-04-01", f.IssuedFrom.Format("2006-01-02"))
	require.Equal(t, "2026-04-30", f.IssuedTo.Format("2006-01-02"))
	require.Equal(t, listquery.Asc, f.Sort.Dir)

	for raw, code := range map[string]string{
		"number=47&customer=Asha": "invalid_filter",
		"status=x":                "invalid_filter",
		"sort=grand_total:desc":   "invalid_sort",
		"customer=ab":             "customer_query_too_short",
		"customer_lead_id=nope":   "invalid_customer_lead_id",
		"issued_from=2026-13-01":  "invalid_issued_from",
	} {
		_, err := parse(raw)
		var refused *listquery.Error
		require.ErrorAs(t, err, &refused, raw)
		require.Equal(t, code, refused.Code, raw)
	}
}
