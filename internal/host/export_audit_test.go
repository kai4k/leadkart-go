package host_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

const exportRoute = "GET /api/v1/things/export"

// ADR 0092: an export's row is api.export and carries the file's format, row count and filters; a file
// cut short and a refused export are not successes.
func TestWriteAudit_AnExportRowIsAPIExportWithItsMembers(t *testing.T) {
	t.Parallel()
	person, tn := uuid.NewString(), uuid.NewString()
	params := map[string]string{"from": "2026-04-01", "q": "set"}
	row := func(status int, code string, ex *authn.ExportRecord) audit.Entry {
		t.Helper()
		e, err := host.RowEntry(authn.WriteRecord{
			Method: http.MethodGet, Route: exportRoute, Status: status, Code: code, PersonID: person, TenantID: tn,
			IsExport: true, Export: ex,
		}, uuid.Nil, nil)
		require.NoError(t, err)
		return e
	}

	done := row(http.StatusOK, "", &authn.ExportRecord{Format: "csv", Rows: 3, Params: params})
	assert.Equal(t, audit.ActionAPIExport, done.Action)
	assert.True(t, done.Succeeded)
	assert.Empty(t, done.FailureReason)
	p := hosttest.WritePayloadOf(t, done)
	assert.Equal(t, "csv", p["format"])
	assert.InDelta(t, 3, p["rows"], 0)
	assert.Equal(t, map[string]any{"from": "2026-04-01", "q": "set"}, p["params"]) // arch-test:bare-any-generic — a free-form payload in a test

	empty := hosttest.WritePayloadOf(t, row(http.StatusOK, "", &authn.ExportRecord{Format: "xlsx"}))
	assert.Contains(t, empty, "rows", "an export of nothing says so")

	cut := row(http.StatusOK, "", &authn.ExportRecord{Format: "csv", Rows: 200, Aborted: true})
	assert.False(t, cut.Succeeded)
	assert.Equal(t, tablehttp.CodeExportAborted, cut.FailureReason)
	p = hosttest.WritePayloadOf(t, cut)
	assert.Equal(t, tablehttp.CodeExportAborted, p["code"])
	assert.InDelta(t, 200, p["rows"], 0)

	refused := row(http.StatusForbidden, "permission_denied", &authn.ExportRecord{Format: "csv"})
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
		Method: http.MethodGet, Route: exportRoute, Status: http.StatusForbidden, Code: "tenant_scope_not_supported",
		PersonID: uuid.NewString(), TenantID: uuid.NewString(), IsPlatform: true, Scoped: true, ScopeReason: "support ticket 4412",
		IsExport: true, Export: &authn.ExportRecord{Format: "csv"},
	})

	require.Len(t, w.Rows, 1)
	assert.Equal(t, audit.ActionAPIExport, w.Rows[0].Action)
	p := hosttest.WritePayloadOf(t, w.Rows[0])
	assert.Equal(t, true, p["is_platform"])
	assert.Equal(t, "support ticket 4412", p["reason"])
}
