package host_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

const (
	exportRoute     = "POST /api/v1/things/export"
	exportFileRoute = "GET /api/v1/exports/{id}/file"
)

// ADR 0092, ADR 0094: the ask and the download are each an api.export row; only the download says how
// many rows left, and a refused export is no success.
func TestWriteAudit_AnExportRowIsAPIExportWithItsMembers(t *testing.T) {
	t.Parallel()
	person, tn := uuid.NewString(), uuid.NewString()
	params := map[string]string{"from": "2026-04-01", "q": "set"}
	row := func(route string, status int, code string, ex *authn.ExportRecord) audit.Entry {
		t.Helper()
		e, err := host.RowEntry(authn.WriteRecord{
			Method: strings.Fields(route)[0], Route: route, Status: status, Code: code, PersonID: person, TenantID: tn,
			IsExport: true, Export: ex,
		}, uuid.Nil, nil)
		require.NoError(t, err)
		return e
	}

	asked := row(exportRoute, http.StatusAccepted, "", &authn.ExportRecord{Format: "csv", Params: params})
	assert.Equal(t, audit.ActionAPIExport, asked.Action)
	assert.True(t, asked.Succeeded)
	assert.Empty(t, asked.FailureReason)
	p := hosttest.WritePayloadOf(t, asked)
	assert.Equal(t, "csv", p["format"])
	assert.Equal(t, map[string]any{"from": "2026-04-01", "q": "set"}, p["params"]) // arch-test:bare-any-generic — a free-form payload in a test
	assert.NotContains(t, p, "rows", "nothing has left yet")

	got := hosttest.WritePayloadOf(t, row(exportFileRoute, http.StatusOK, "", &authn.ExportRecord{Format: "csv", Rows: 3}))
	assert.InDelta(t, 3, got["rows"], 0)
	empty := hosttest.WritePayloadOf(t, row(exportFileRoute, http.StatusOK, "", &authn.ExportRecord{Format: "xlsx"}))
	assert.Contains(t, empty, "rows", "a download of nothing says so")

	refused := row(exportRoute, http.StatusForbidden, "permission_denied", &authn.ExportRecord{Format: "csv"})
	assert.Equal(t, audit.ActionAPIExport, refused.Action)
	assert.False(t, refused.Succeeded)
	assert.Equal(t, "permission_denied", refused.FailureReason)
	assert.NotContains(t, hosttest.WritePayloadOf(t, refused), "rows")
}

// An operator who tries to export from inside a company gets one row, the export's, not a second
// platform.scope.write.
func TestWriteAudit_AnOperatorsExportAttemptIsOneRow(t *testing.T) {
	t.Parallel()
	w := &hosttest.StrictWriterFake{}
	rec, _, _ := hosttest.NewTestWriteRecorder(t, w)

	rec(t.Context(), authn.WriteRecord{
		Method: http.MethodPost, Route: exportRoute, Status: http.StatusForbidden, Code: "tenant_scope_not_supported",
		PersonID: uuid.NewString(), TenantID: uuid.NewString(), IsPlatform: true, Scoped: true, ScopeReason: "support ticket 4412",
		IsExport: true, Export: &authn.ExportRecord{Format: "csv"},
	})

	require.Len(t, w.Rows, 1)
	assert.Equal(t, audit.ActionAPIExport, w.Rows[0].Action)
	p := hosttest.WritePayloadOf(t, w.Rows[0])
	assert.Equal(t, true, p["is_platform"])
	assert.Equal(t, "support ticket 4412", p["reason"])
}
