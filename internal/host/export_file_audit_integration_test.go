//go:build integration

// arch-test:no-timeout-needed — every call runs under t.Context against a local database.
// arch-test:no-synctest — real HTTP and database.
package host_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	exportsadapters "github.com/leadkart/leadkart-go/internal/exports/adapters"
	exportsapp "github.com/leadkart/leadkart-go/internal/exports/app"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// ADR 0092: the served chain records one api.export row for a download.
func TestExportFile_LeavesOneExportRow(t *testing.T) {
	t.Parallel()
	const route = "POST /api/v1/open/export"
	f := hosttest.NewExportsFixture(t, []exportsapp.Builder{{Name: "open", Route: route}})
	owner := f.RegisterAndLogin(t, "exports")
	repo := exportsadapters.NewExportRequestRepository(hosttest.DepsOf(f.Pool, time.Now).Tx)
	tenant := tenancy.ID(owner.TenantID)
	e, err := exportrequest.New(exportrequest.ID(uuid.NewString()), tenant, owner.MembershipID,
		exportrequest.Spec{Route: route, Name: "things", Format: "csv"}, []byte(`{}`), time.Now())
	require.NoError(t, err)
	id, err := repo.Add(t.Context(), e)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "things.csv")
	require.NoError(t, os.WriteFile(path, []byte("a,b\n1,2\n"), 0o600))
	require.NoError(t, repo.PutFile(t.Context(), tenant, id, path))
	require.NoError(t, repo.UpdateByID(t.Context(), tenant, id, func(e *exportrequest.ExportRequest) error {
		return e.MarkReady("things.csv", 1, time.Now())
	}))

	got := f.AuthedJSON(t, http.MethodGet, "/api/v1/exports/"+id.String()+"/file", owner.AccessToken, nil)

	f.WantStatus(t, "file", got, http.StatusOK)
	rows := hosttest.WriteAuditRows(t, f.Pool, "GET /api/v1/exports/{id}/file", "", "")
	require.Len(t, rows, 1)
	require.Equal(t, audit.ActionAPIExport, rows[0].Action)
	require.True(t, rows[0].Succeeded)
}
