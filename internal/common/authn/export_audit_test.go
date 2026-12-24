package authn_test

import (
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/authn"
)

const exportPath = "/api/v1/x/export"

// exportTree is the API's shape in small: the write audit around a mux with one export route behind
// the auth gate, and two ordinary reads.
func exportTree(rows *writeLog, export http.HandlerFunc) http.Handler {
	v := &fakeVerifier{claims: withFreshness(memberClaims())}
	gate := authn.RequireFreshStamp(v, alwaysFresh{})
	read := gate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "{}") }))
	mux := http.NewServeMux()
	mux.Handle("GET "+exportPath, gate(export))
	mux.Handle("GET /api/v1/x", read)
	mux.Handle("GET /api/v1/x/{id}", read)
	return authn.AuditWrites(rows.record, time.Now)(mux)
}

func TestAuditWrites_RecordsAnExportRouteOnce(t *testing.T) {
	t.Parallel()
	var rows writeLog
	h := exportTree(&rows, func(w http.ResponseWriter, r *http.Request) {
		authn.NoteExport(r.Context(), authn.ExportRecord{Format: "csv", Rows: 3, Params: map[string]string{"status": "open"}})
		w.WriteHeader(http.StatusOK)
	})

	serveAudit(t, h, auditReq(t, http.MethodGet, exportPath+"?format=csv"))

	got := onlyRow(t, &rows)
	assert.Equal(t, http.MethodGet, got.Method)
	assert.Equal(t, "GET "+exportPath, got.Route)
	assert.True(t, got.IsExport)
	assert.Equal(t, memberClaims().Subject, got.PersonID)
	require.NotNil(t, got.Export)
	assert.Equal(t, authn.ExportRecord{Format: "csv", Rows: 3, Params: map[string]string{"status": "open"}}, *got.Export)
}

func TestAuditWrites_LeavesOrdinaryReadsAlone(t *testing.T) {
	t.Parallel()
	var rows writeLog
	h := exportTree(&rows, func(http.ResponseWriter, *http.Request) {})

	serveAudit(t, h, auditReq(t, http.MethodGet, "/api/v1/x"))
	serveAudit(t, h, auditReq(t, http.MethodGet, "/api/v1/x/"+auditThing))
	// a record whose id happens to be "export" is still the record read, not an export
	serveAudit(t, h, auditReq(t, http.MethodGet, "/api/v1/x/other/export"))

	assert.Empty(t, rows.rows)
}

func TestAuditWrites_ARefusedExportIsAPIExport(t *testing.T) {
	t.Parallel()
	var rows writeLog
	h := exportTree(&rows, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":"forbidden"}`)
	})

	serveAudit(t, h, auditReq(t, http.MethodGet, exportPath))

	got := onlyRow(t, &rows)
	assert.Equal(t, http.StatusForbidden, got.Status)
	assert.Equal(t, "forbidden", got.Code)
	assert.True(t, got.IsExport)
	assert.Nil(t, got.Export)
}

// A refusal before the handler still says which file was asked for, when the query names one of
// the formats; a client's other words are never kept.
func TestAuditWrites_ARefusedExportKeepsOnlyAKnownFormat(t *testing.T) {
	t.Parallel()
	for query, want := range map[string]*authn.ExportRecord{
		"?format=xlsx":        {Format: "xlsx"},
		"?format=9876543210":  nil,
		"?format=CSV":         nil,
		"?q=9876543210&x=csv": nil,
	} {
		var rows writeLog
		h := exportTree(&rows, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })

		serveAudit(t, h, auditReq(t, http.MethodGet, exportPath+query))

		assert.Equal(t, want, onlyRow(t, &rows).Export, query)
	}
}

func TestAuditWrites_AnAbortedStreamStillRecords(t *testing.T) {
	t.Parallel()
	var rows writeLog
	h := exportTree(&rows, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		authn.NoteExport(r.Context(), authn.ExportRecord{Format: "xlsx", Rows: 2, Aborted: true})
		panic(http.ErrAbortHandler)
	})

	func() {
		defer func() { assert.Equal(t, http.ErrAbortHandler, recover()) }()
		serveAudit(t, h, auditReq(t, http.MethodGet, exportPath))
	}()

	got := onlyRow(t, &rows)
	assert.Equal(t, http.StatusOK, got.Status)
	require.NotNil(t, got.Export)
	assert.True(t, got.Export.Aborted)
}

func TestAuditRefusalsBeforeRouting_RecordsARefusedExport(t *testing.T) {
	t.Parallel()
	var rows writeLog
	v := &fakeVerifier{claims: withFreshness(memberClaims())}
	cfg := authn.RefusalAuditConfig{
		Verifier: v, Stamps: alwaysFresh{},
		RouteOf: func(r *http.Request) string {
			if r.URL.Path == exportPath {
				return "GET " + exportPath
			}
			return "GET /api/v1/x/{id}"
		},
		Record:            rows.record,
		RecordSummaries:   (&summaryLog{}).record,
		Anonymous:         (&refusalCounts{}).anonymous,
		Suppressed:        (&refusalCounts{}).suppress,
		SummariesDeferred: (&summaryLog{}).deferRows,
		Now:               time.Now,
	}
	h := authn.AuditRefusalsBeforeRouting(cfg)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))

	serveAudit(t, h, auditReq(t, http.MethodGet, "/api/v1/x/other/export")) // a record read, not an export
	serveAudit(t, h, auditReq(t, http.MethodGet, "/api/v1/x"))
	require.Empty(t, rows.rows)
	serveAudit(t, h, auditReq(t, http.MethodGet, exportPath+"?format=csv"))

	got := onlyRow(t, &rows)
	assert.True(t, got.IsExport)
	assert.True(t, got.BeforeRouting)
	assert.Equal(t, http.StatusTooManyRequests, got.Status)
	assert.Equal(t, &authn.ExportRecord{Format: "csv"}, got.Export)
}

func TestImpersonationRefused_EveryExportRoute(t *testing.T) {
	t.Parallel()
	assert.True(t, authn.ImpersonationRefused("GET /api/v1/crm/leads/export"))
	assert.False(t, authn.ImpersonationRefused("GET /api/v1/crm/leads"))
	assert.False(t, authn.ImpersonationRefused("GET /api/v1/crm/leads/{leadId}"))
}

func TestIsExportRoute_IsAnExportOrABuiltFile(t *testing.T) {
	t.Parallel()
	assert.True(t, authn.IsExportRoute("GET /api/v1/crm/leads/export"))
	assert.True(t, authn.IsExportRoute("POST /api/v1/crm/leads/export"))
	assert.True(t, authn.IsExportRoute("GET /api/v1/exports/{id}/file"))
	assert.False(t, authn.IsExportRoute("PUT /api/v1/crm/leads/export"))
	assert.False(t, authn.IsExportRoute("GET /api/v1/exports/{id}"))
	assert.False(t, authn.IsExportRoute("GET /api/v1/documents/files/{id}/file"))
	assert.False(t, authn.IsExportRoute("GET /api/v1/crm/exports"))
	assert.False(t, authn.IsExportRoute(""))
}

func TestNoteExport_OutsideAnExportDoesNothing(t *testing.T) {
	t.Parallel()
	assert.NotPanics(t, func() { authn.NoteExport(t.Context(), authn.ExportRecord{Rows: 1}) })
}
