package ports

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

type neverAsked struct{}

func (neverAsked) Request(context.Context, string, string, tablehttp.Format, url.Values) (string, error) {
	return "", errors.New("a refused ask must not be stored")
}

// pagedReceivables serves 200, 200 and 7 rows, one more than the page while there is a next one.
type pagedReceivables struct {
	capturingReceivables
	after *[]string
}

func (p pagedReceivables) ListOpen(_ context.Context, _ tenancy.ID, _ query.ReceivableFilter, c pagination.Cursor, limit int) ([]query.ReceivableView, error) {
	from := len(*p.after) * 200
	*p.after = append(*p.after, c.ID)
	var rows []query.ReceivableView
	for i := from; i < 407 && len(rows) < limit; i++ {
		rows = append(rows, query.ReceivableView{DocumentID: docID(i), InvoiceNumber: fmt.Sprintf("INV-%03d", i), DueOn: time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC)})
	}
	return rows, nil
}

func docID(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }

type unreadOrders struct{ query.OrderReader }

func exportTestApp(rows query.ReceivableReader) app.Application {
	clock := query.WithClock(func() time.Time { return time.Date(2027, 4, 30, 6, 0, 0, 0, time.UTC) })
	return app.Application{Leads: unusedLeadSource{}, LeadTeam: noTeam{}, Queries: app.Queries{
		ListOrdersPage:  query.NewListOrdersPageHandler(unreadOrders{}, unusedLeadSource{}, query.WithPolicy(fixedChequePolicy{})),
		ListReceivables: query.NewListReceivablesPageHandler(rows, unusedLeadSource{}, query.WithPolicy(fixedChequePolicy{}), clock),
	}}
}

// The same bad filter answers the same problem from the list and from the export.
func TestOrdersListRequest_IsTheListsParser(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	perms := permission.IdentityPermissions.Orders
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mux := http.NewServeMux()
	AddRoutes(mux, log, app.Application{Leads: unusedLeadSource{}, LeadTeam: noTeam{}},
		claimsVerifier{&jwt.Claims{
			RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()}, SecurityStamp: "s", FamilyID: uuid.NewString(),
			MembershipID: uuid.NewString(), TenantID: tid.String(), TenantSlug: "acme",
			Permissions: []string{perms.Orders.Read, perms.Orders.ReadAll, perms.Orders.Export, perms.Payments.Read, perms.Payments.Export, perms.Invoices.Read, perms.Invoices.Export},
		}}, freshStamps{}, tablehttp.NewExporter(log, time.Now), neverAsked{})

	call := func(method, target string) (int, string) {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(""))
		r.Header.Set("Authorization", "Bearer x")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		var body listAnswer
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
		return rec.Code, body.Error
	}
	for list, bad := range map[string][]string{
		"/api/v1/orders/orders":            {"status=nope", "placed_from=2027-13-01", "sort=bogus", "customer=ab"},
		"/api/v1/orders/receivables":       {"status=nope", "bucket=nope", "outstanding_min=-1", "cheque_in_hand=yes"},
		"/api/v1/orders/customer-accounts": {"sort=bogus", "customer=ab"},
		"/api/v1/orders/invoices":          {"status=nope", "issued_from=2027-13-01", "sort=bogus", "customer=ab"},
	} {
		for _, q := range bad {
			listCode, listErr := call(http.MethodGet, list+"?"+q)
			exportCode, exportErr := call(http.MethodPost, list+"/export?format=csv&"+q)
			require.Equal(t, http.StatusBadRequest, listCode, list+" "+q)
			require.Equal(t, listCode, exportCode, list+" "+q)
			require.Equal(t, listErr, exportErr, list+" "+q)
		}
	}
}

// The builder follows the list's cursor to the end: 200 + 200 + 7 rows make one file.
func TestExportReceivables_WalksEveryPage(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	perms := permission.IdentityPermissions.Orders
	var after []string
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	builders := ExportBuilders(tablehttp.NewExporter(log, time.Now), exportTestApp(pagedReceivables{after: &after}), log)
	due := builders[1]
	require.Equal(t, "Due", due.Name)

	ctx := tenancy.WithID(authn.ActingAs(t.Context(), &jwt.Claims{
		MembershipID: uuid.NewString(), TenantID: tid.String(),
		Permissions: []string{perms.Payments.Read, perms.Orders.Read, perms.Orders.ReadAll},
	}), tid)
	var file bytes.Buffer
	built, err := due.Build(ctx, tablehttp.FormatCSV, url.Values{}, &file)
	require.NoError(t, err)
	require.Equal(t, 407, built.Rows)

	records, err := csv.NewReader(&file).ReadAll()
	require.NoError(t, err)
	require.Len(t, records, 408) // the header
	require.Equal(t, []string{"", docID(199), docID(399)}, after)
}

// A file built with the whole lead scope is refused at download once the requester loses that scope.
func TestOrdersExports_DownloadRechecksTheLeadScope(t *testing.T) {
	t.Parallel()
	orders := permission.IdentityPermissions.Orders.Orders
	quotations := permission.IdentityPermissions.Orders.Quotations
	log := slog.New(slog.DiscardHandler)
	for _, b := range ExportBuilders(tablehttp.NewExporter(log, time.Now), exportTestApp(pagedReceivables{after: &[]string{}}), log) {
		switch b.Name {
		case "Quotations":
			require.ElementsMatch(t, []string{quotations.ReadAll, quotations.ReadTeam}, b.IfHeld, b.Name)
		case "Deposit slips":
			require.Empty(t, b.IfHeld, b.Name) // slips are not lead scoped
		default:
			require.ElementsMatch(t, []string{orders.ReadAll, orders.ReadTeam}, b.IfHeld, b.Name)
		}
	}
}
