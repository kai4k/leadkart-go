//go:build integration

// arch-test:no-timeout-needed — NewExportsFixture → StartWiredPostgresForHTTP bounds the container;
// every request uses t.Context().
//
// arch-test:no-synctest — the proofs run the real routes and the real build job against a real Postgres.

// The lead file holds what the list shows the member who asked, up to the cap.

package ports_test

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	exportsadapters "github.com/leadkart/leadkart-go/internal/exports/adapters"
	exportsjobs "github.com/leadkart/leadkart-go/internal/exports/app/jobs"
	exportsbuilders "github.com/leadkart/leadkart-go/internal/exports/ports/builders"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

type builtLeads struct{ body []byte }

func (b *builtLeads) PutFile(_ context.Context, _, path, _ string) error {
	body, err := os.ReadFile(path) //nolint:gosec // the worker's own temp file
	b.body = body
	return err
}

// exportedLeads asks for the list's CSV, runs the build job and returns the rows under their headers.
func exportedLeads(t *testing.T, f hosttest.HTTPFixture, tok, query string) (header []string, rows [][]string) {
	t.Helper()
	asked := time.Now()
	got := f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads/export?format=csv"+query, tok, nil)
	require.Equal(t, http.StatusAccepted, got.Status, string(got.Body))
	require.Less(t, time.Since(asked), 2*time.Second, "the ask must not wait for the file")
	var accepted struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(got.Body, &accepted))

	tx := hosttest.DepsOf(f.Pool, time.Now).Tx
	log := hosttest.SilentLogger()
	builders := exportsbuilders.From(crmports.ExportBuilders(tablehttp.NewExporter(log, time.Now),
		bridges.NewCrmLists(tx, time.Now, host.NewProductionHierarchyReader(tx)), bridges.NewMemberNames(tx), log)...)
	file := &builtLeads{}
	worker := exportsjobs.NewBuildWorker(exportsadapters.NewExportRequestRepository(tx), file, builders, time.Now, slog.New(slog.DiscardHandler))
	started := time.Now()
	require.NoError(t, worker.Work(t.Context(), &river.Job[exportsjobs.BuildJob]{
		JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: 1},
		Args:   exportsjobs.BuildJob{TenantID: hosttest.TenantOfToken(t, tok), RequestID: accepted.ID},
	}))
	t.Logf("built in %s", time.Since(started))

	all, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(file.body, []byte("\ufeff")))).ReadAll()
	require.NoError(t, err)
	require.NotEmpty(t, all)
	return all[0], all[1:]
}

func leadColumn(t *testing.T, header []string, rows [][]string, column string) []string {
	t.Helper()
	at := slices.Index(header, column)
	require.GreaterOrEqual(t, at, 0, "header %v", header)
	cells := []string{}
	for _, row := range rows {
		cells = append(cells, row[at])
	}
	return cells
}

func listedLeads(t *testing.T, f hosttest.HTTPFixture, tok, query string) []string {
	t.Helper()
	got := f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads?page_size=100"+query, tok, nil)
	require.Equal(t, http.StatusOK, got.Status, string(got.Body))
	var page leadListPage
	require.NoError(t, json.Unmarshal(got.Body, &page))
	names := []string{}
	for _, l := range page.Items {
		names = append(names, l.ContactName)
	}
	return names
}

func TestLeadsExport_FollowsTheListScope(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewExportsFixture(t, nil)
	owner := f.RegisterAndLogin(t, "leadscope")
	manager, rep := f.CreateMember(t, owner, "leadmgr"), f.CreateMember(t, owner, "leadrep")
	for member, name := range map[string]string{
		manager.MembershipID: role.SystemRoles.Tenant.SalesManager,
		rep.MembershipID:     role.SystemRoles.Tenant.SalesExecutive,
	} {
		f.AssignRole(t, owner.AccessToken, member, f.RoleIDByName(t, owner.AccessToken, name))
	}
	f.SetManager(t, owner.AccessToken, rep.MembershipID, manager.MembershipID)
	crmtest.SeedLeads(t.Context(), t, f.Pool,
		crmtest.Lead{TenantID: owner.TenantID, Name: "Reps lead", Phone: hosttest.UniquePhone(), Assignee: rep.MembershipID},
		crmtest.Lead{TenantID: owner.TenantID, Name: "Owners lead", Phone: hosttest.UniquePhone(), Assignee: owner.MembershipID})

	managerTok := f.LoginToken(t, manager.Email, manager.Password)
	for who, c := range map[string]struct {
		tok, query string
		want       []string
	}{
		"owner":                         {owner.AccessToken, "&sort=name:asc", []string{"Owners lead", "Reps lead"}},
		"sales manager":                 {managerTok, "", []string{"Reps lead"}},
		"manager probing outside scope": {managerTok, "&owner=" + owner.MembershipID, []string{}},
	} {
		header, rows := exportedLeads(t, f, c.tok, c.query)

		require.Equal(t, c.want, leadColumn(t, header, rows, "Name"), who)
		require.Equal(t, listedLeads(t, f, c.tok, c.query), leadColumn(t, header, rows, "Name"), who)
	}
}

func TestLeadsExport_OwnerNamesResolveAndNoPhoneIsBlank(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewExportsFixture(t, nil)
	owner := f.RegisterAndLogin(t, "leadnames")
	rep := f.CreateMember(t, owner, "leaver")
	crmtest.SeedLeads(t.Context(), t, f.Pool,
		crmtest.Lead{TenantID: owner.TenantID, Name: "Held", Phone: "+919800000001", Assignee: rep.MembershipID},
		crmtest.Lead{TenantID: owner.TenantID, Name: "Pool", Import: ids.NewV7().String(), SourceKey: "pool-1"})
	require.Equal(t, http.StatusOK, f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+rep.MembershipID+"/departures",
		owner.AccessToken, map[string]string{"reason": "left the company"}).Status)

	header, rows := exportedLeads(t, f, owner.AccessToken, "&sort=name:asc")

	require.Equal(t, []string{"Held", "Pool"}, leadColumn(t, header, rows, "Name"))
	require.Equal(t, []string{"9800000001", ""}, leadColumn(t, header, rows, "Mobile"))
	owners := leadColumn(t, header, rows, "Owner")
	require.NotEmpty(t, owners[0], "a leaver is still named")
	require.Empty(t, owners[1])
}

func TestLeadsExport_BuildsAHundredThousandRows(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewExportsFixture(t, nil)
	owner := f.RegisterAndLogin(t, "leadbulk")
	seed := func(from, to int) {
		t.Helper()
		require.NoError(t, pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(owner.TenantID), func(ctx context.Context, tx pgx.Tx) error {
			for i := from; i < to; i++ {
				if err := crmtest.InsertLead(ctx, tx, crmtest.Lead{TenantID: owner.TenantID, Name: fmt.Sprintf("Bulk %06d", i), Phone: fmt.Sprintf("+9197%08d", i)}); err != nil {
					return err
				}
			}
			return nil
		}))
	}
	seed(0, tablehttp.MaxExportRows)

	_, rows := exportedLeads(t, f, owner.AccessToken, "")

	require.Len(t, rows, tablehttp.MaxExportRows)

	seed(tablehttp.MaxExportRows, tablehttp.MaxExportRows+1)
	got := f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads/export?format=csv", owner.AccessToken, nil)
	require.Equal(t, http.StatusUnprocessableEntity, got.Status, string(got.Body))
	require.Contains(t, string(got.Body), "export_too_large")
}
