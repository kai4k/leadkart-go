//go:build integration

// arch-test:no-timeout-needed — NewExportsFixture → StartWiredPostgresForHTTP bounds the container;
// every request uses t.Context().
//
// arch-test:no-synctest — the proofs run the real routes and the real build job against a real Postgres.

// The Orders and Due files hold what the list shows the member who asked, and each ask leaves one
// api.export row.

package ports_test

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	exportsadapters "github.com/leadkart/leadkart-go/internal/exports/adapters"
	exportsjobs "github.com/leadkart/leadkart-go/internal/exports/app/jobs"
	exportsbuilders "github.com/leadkart/leadkart-go/internal/exports/ports/builders"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

type builtFile struct{ body []byte }

func (b *builtFile) PutFile(_ context.Context, _, path, _ string) error {
	body, err := os.ReadFile(path) //nolint:gosec // the worker's own temp file
	b.body = body
	return err
}

// exportedColumn asks for the list's CSV, runs the build job and returns one column's cells.
func exportedColumn(t *testing.T, f hosttest.HTTPFixture, tok, path, column string) []string {
	t.Helper()
	got := f.AuthedJSON(t, http.MethodPost, path, tok, nil)
	require.Equal(t, http.StatusAccepted, got.Status, string(got.Body))
	var accepted struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(got.Body, &accepted))

	tx := hosttest.DepsOf(f.Pool, time.Now).Tx
	log := hosttest.SilentLogger()
	builders := exportsbuilders.From(ordersports.ExportBuilders(tablehttp.NewExporter(log, time.Now),
		bridges.NewOrdersLists(tx, time.Now, host.NewProductionHierarchyReader(tx)), log)...)
	file := &builtFile{}
	worker := exportsjobs.NewBuildWorker(exportsadapters.NewExportRequestRepository(tx), file, builders, time.Now, slog.New(slog.DiscardHandler))
	require.NoError(t, worker.Work(t.Context(), &river.Job[exportsjobs.BuildJob]{
		JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: 1},
		Args:   exportsjobs.BuildJob{TenantID: hosttest.TenantOfToken(t, tok), RequestID: accepted.ID},
	}))

	rows, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(file.body, []byte("\ufeff")))).ReadAll()
	require.NoError(t, err)
	require.NotEmpty(t, rows)
	at := slices.Index(rows[0], column)
	require.GreaterOrEqual(t, at, 0, "header %v", rows[0])
	var cells []string
	for _, row := range rows[1:] {
		cells = append(cells, row[at])
	}
	return cells
}

// listedColumn is one string field of the list's rows, in the list's order.
func listedColumn(t *testing.T, f hosttest.HTTPFixture, tok, path, field string) []string {
	t.Helper()
	got := f.AuthedJSON(t, http.MethodGet, path, tok, nil)
	require.Equal(t, http.StatusOK, got.Status, string(got.Body))
	var page struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal(got.Body, &page))
	var cells []string
	for _, item := range page.Items {
		v, ok := item[field].(string)
		require.True(t, ok, "%s in %v", field, item)
		cells = append(cells, v)
	}
	return cells
}

func TestOrdersExports_FollowTheOrdersScope(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewExportsFixture(t, nil)
	owner := f.RegisterAndLogin(t, "dueexport")
	manager, rep := f.CreateMember(t, owner, "duemgr"), f.CreateMember(t, owner, "duerep")
	accounts := f.CreateMember(t, owner, "dueacc")
	for member, name := range map[string]string{
		manager.MembershipID:  role.SystemRoles.Tenant.SalesManager,
		rep.MembershipID:      role.SystemRoles.Tenant.SalesExecutive,
		accounts.MembershipID: role.SystemRoles.Tenant.AccountsManager,
	} {
		f.AssignRole(t, owner.AccessToken, member, f.RoleIDByName(t, owner.AccessToken, name))
	}
	f.SetManager(t, owner.AccessToken, rep.MembershipID, manager.MembershipID)

	// one invoice for a lead of the manager's team, one for a lead of the owner's
	for _, assignee := range []string{rep.MembershipID, owner.MembershipID} {
		_, orderID := f.QuoteAndOrder(t, owner.AccessToken, f.SeedLeadAssignedTo(t, owner.TenantID, assignee))
		orderPath := "/api/v1/orders/orders/" + orderID
		hosttest.PayToken(t, f, owner.AccessToken, orderID, 25000)
		require.Equal(t, http.StatusOK, f.AuthedJSON(t, http.MethodPost, orderPath+"/confirm", owner.AccessToken, nil).Status)
		hosttest.EnsureStockHeld(t, f, owner.AccessToken, orderPath)
		require.Equal(t, http.StatusOK, f.AuthedJSON(t, http.MethodPost, orderPath+"/pack", owner.AccessToken,
			ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100}).Status)
		require.Equal(t, http.StatusOK, f.AuthedJSON(t, http.MethodPost, orderPath+"/invoice", owner.AccessToken, nil).Status)
		hosttest.StartOrderEventStack(t, f.Pool)
		hosttest.WaitForReceivableOpen(t, f, owner.AccessToken, orderPath)
	}
	const list = "/api/v1/orders/receivables"

	for _, c := range []struct {
		who  string
		tok  string
		want int
	}{
		{"sales manager", f.LoginToken(t, manager.Email, manager.Password), 1},
		{"accounts manager", f.LoginToken(t, accounts.Email, accounts.Password), 2},
	} {
		file := exportedColumn(t, f, c.tok, list+"/export?format=csv", "Invoice number")

		require.Len(t, file, c.want, c.who)
		require.Equal(t, listedColumn(t, f, c.tok, list, "invoice_number"), file, c.who)
	}
}

// Each invoice's parts add up to its total in the file, and the file holds the list's rows.
func TestInvoicesExport_SameRowsAsTheListAndHeadsAddUp(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewExportsFixture(t, nil)
	owner := f.RegisterAndLogin(t, "invexport")
	_, orderID := f.QuoteAndOrder(t, owner.AccessToken, f.SeedLeadAssignedTo(t, owner.TenantID, owner.MembershipID))
	orderPath := "/api/v1/orders/orders/" + orderID
	hosttest.PayToken(t, f, owner.AccessToken, orderID, 25000)
	require.Equal(t, http.StatusOK, f.AuthedJSON(t, http.MethodPost, orderPath+"/confirm", owner.AccessToken, nil).Status)
	hosttest.EnsureStockHeld(t, f, owner.AccessToken, orderPath)
	require.Equal(t, http.StatusOK, f.AuthedJSON(t, http.MethodPost, orderPath+"/pack", owner.AccessToken,
		ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100}).Status)
	require.Equal(t, http.StatusOK, f.AuthedJSON(t, http.MethodPost, orderPath+"/invoice", owner.AccessToken, nil).Status)

	const list, export = "/api/v1/orders/invoices", "/api/v1/orders/invoices/export?format=csv"
	file := exportedColumn(t, f, owner.AccessToken, export, "Number")

	require.Len(t, file, 1)
	require.Equal(t, listedColumn(t, f, owner.AccessToken, list, "number_display"), file)
	require.Empty(t, exportedColumn(t, f, owner.AccessToken, export+"&status=cancelled", "Number"))
	var sum float64
	for _, column := range []string{"Taxable value", "CGST", "SGST", "IGST", "Round off"} {
		v, err := strconv.ParseFloat(exportedColumn(t, f, owner.AccessToken, export, column)[0], 64)
		require.NoError(t, err)
		sum += v
	}
	total, err := strconv.ParseFloat(exportedColumn(t, f, owner.AccessToken, export, "Total")[0], 64)
	require.NoError(t, err)
	require.InDelta(t, total, sum, 0.001)
}

func TestOrdersExports_SameFiltersAsTheList(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewExportsFixture(t, nil)
	owner := f.RegisterAndLogin(t, "orderexport")
	hosttest.OrdersConfirmedOrder(t, f, owner.AccessToken)
	hosttest.OrdersApprovedOrder(t, f, owner.AccessToken)
	hosttest.OrdersConfirmedOrder(t, f, owner.AccessToken)
	query := "?status=confirmed&placed_from=" + time.Now().AddDate(0, 0, -1).Format(time.DateOnly)

	file := exportedColumn(t, f, owner.AccessToken, "/api/v1/orders/orders/export"+query+"&format=csv", "Number")

	require.Len(t, file, 2)
	require.Equal(t, listedColumn(t, f, owner.AccessToken, "/api/v1/orders/orders"+query, "number_display"), file)
}

func TestOrdersExports_AuditRow(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewExportsFixture(t, nil)
	owner := f.RegisterAndLogin(t, "orderaudit")
	rep := f.CreateMember(t, owner, "auditrep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.LoginToken(t, rep.Email, rep.Password)
	const customer = "00000000-0000-7000-8000-000000000001"
	filters := "?status=confirmed&placed_from=2026-01-01&placed_to=2026-01-31&customer_lead_id=" + customer + "&customer=Asha+Medicals"

	for _, c := range []struct {
		route string
		tok   string
		ok    bool
	}{
		{"/api/v1/orders/orders/export", owner.AccessToken, true},
		{"/api/v1/orders/receivables/export", repTok, false},
		{"/api/v1/orders/customer-accounts/export", repTok, false},
	} {
		query := "?format=csv"
		if c.ok {
			query = filters + "&format=csv"
		}

		got := f.AuthedJSON(t, http.MethodPost, c.route+query, c.tok, nil)

		rows := hosttest.WriteAuditRows(t, f.Pool, "POST "+c.route, "", "")
		require.Len(t, rows, 1, c.route)
		require.Equal(t, audit.ActionAPIExport, rows[0].Action)
		require.Equal(t, c.ok, rows[0].Succeeded, "%s: %d %s", c.route, got.Status, got.Body)
		if !c.ok {
			require.Equal(t, http.StatusForbidden, got.Status, string(got.Body))
			continue
		}
		require.Equal(t, http.StatusAccepted, got.Status, string(got.Body))
		require.Equal(t, []string{"customer", "customer_lead_id", "placed_from", "placed_to", "status"},
			slices.Sorted(maps.Keys(rows[0].Payload.Params)))
		require.Equal(t, "confirmed", rows[0].Payload.Params["status"])
		require.Equal(t, "2026-01-31", rows[0].Payload.Params["placed_to"])
		require.False(t, strings.Contains(rows[0].Payload.Params["customer"], "Asha"), "the search text is kept: %v", rows[0].Payload.Params)
	}
}
