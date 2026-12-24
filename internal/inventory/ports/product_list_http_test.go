package ports

import (
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseProductList_W3(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	schedule, rate := uuid.NewString(), uuid.NewString()
	parse := func(target string) (*httptest.ResponseRecorder, bool) {
		rec := httptest.NewRecorder()
		_, ok := parseProductListQuery(rec, discardLog(), importRequest(t, http.MethodGet, target, "", tid.String()), tid)
		return rec, ok
	}

	lq, ok := parseProductListQuery(httptest.NewRecorder(), discardLog(), importRequest(t, http.MethodGet,
		"/?category=Cardiac&category=General&dosage_form=Tablet&manufacturer=Zed%2C+Pharma&schedule="+schedule+"&gst_rate="+strings.ToUpper(rate)+
			"&hsn=3004&out_of_stock=true&own_brand=true&low_stock=true&expiring_within_days=30", "", tid.String()), tid)
	require.True(t, ok)
	f := lq.Filter
	require.Equal(t, []string{"cardiac", "general"}, f.Categories)
	require.Equal(t, []string{"tablet"}, f.DosageForms)
	require.Equal(t, []string{"zed, pharma"}, f.Manufacturers)
	require.Equal(t, []string{schedule}, f.ScheduleClassIDs)
	require.Equal(t, []string{rate}, f.GSTRateIDs)
	require.Equal(t, "3004", f.HSNPrefix)
	require.True(t, f.OutOfStock)
	require.True(t, f.OwnBrand)
	require.True(t, f.LowStock)
	require.Equal(t, 30, *f.ExpiringWithinDays)

	plain, ok := parseProductListQuery(httptest.NewRecorder(), discardLog(), importRequest(t, http.MethodGet, "/", "", tid.String()), tid)
	require.True(t, ok)
	require.Nil(t, plain.Filter.Categories)
	require.Nil(t, plain.Filter.ScheduleClassIDs)

	for target, code := range map[string]string{
		"/?schedule=h1":            "invalid_filter",
		"/?gst_rate=18":            "invalid_filter",
		"/?hsn=30a4":               "invalid_filter",
		"/?hsn=123456789":          "invalid_filter",
		"/?hsn=30&hsn=31":          "invalid_filter",
		"/?out_of_stock=yes":       "invalid_filter",
		"/?own_brand=1":            "invalid_filter",
		"/?dosage_form=%00":        "invalid_query",
		"/?low_stock=yes":          "invalid_query",
		"/?expiring_within_days=x": "invalid_query",
		"/?sort=price:asc":         "invalid_sort",
		"/?cursor=nonsense":        "invalid_cursor",
	} {
		rec, ok := parse(target)
		require.False(t, ok, target)
		require.Equal(t, http.StatusBadRequest, rec.Code, target)
		require.Contains(t, rec.Body.String(), `"`+code+`"`, target)
	}
}

// Stock value is quantity times purchase price, so ordering by it needs the right to read that price.
func TestParseProductList_StockValueSortNeedsPurchaseBillsRead(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	parse := func(perms ...string) (int, bool) {
		rec := httptest.NewRecorder()
		_, ok := parseProductListQuery(rec, discardLog(), importRequest(t, http.MethodGet, "/?sort=stock_value:desc", "", tid.String(), perms...), tid)
		return rec.Code, ok
	}
	code, ok := parse()
	require.False(t, ok)
	require.Equal(t, http.StatusForbidden, code)
	_, ok = parse(permission.IdentityPermissions.Purchase.Bills.Read)
	require.True(t, ok)
}
