package bulkimport_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
)

// minted is the id the tests' factory mints for a dry run without one.
var minted = uuid.MustParse("0190c000-0000-7000-8000-000000000001")

func mint() uuid.UUID { return minted }

func decodeLanding(t *testing.T, b string) (*httptest.ResponseRecorder, bulkimport.LandingRequest[row], bool) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/purchase/suppliers/bulk", strings.NewReader(b))
	got, ok := bulkimport.DecodeLanding[row](rec, req, mint)
	return rec, got, ok
}

// noImportID is a body without import_id.
func noImportID(t *testing.T, over map[string]any) string {
	t.Helper()
	m := map[string]any{}
	require.NoError(t, json.Unmarshal([]byte(body(t, 2, over)), &m))
	delete(m, "import_id")
	b, err := json.Marshal(m)
	require.NoError(t, err)
	return string(b)
}

func TestDecodeLanding_DryRunWithoutImportIDGetsOne(t *testing.T) {
	t.Parallel()
	_, got, ok := decodeLanding(t, noImportID(t, nil))
	require.True(t, ok)
	require.Equal(t, minted, got.ImportID)
	require.True(t, got.DryRun)
	require.Len(t, got.Rows, 2)

	// a dry run that names its import keeps it
	_, got, ok = decodeLanding(t, body(t, 1, nil))
	require.True(t, ok)
	require.Equal(t, uuid.MustParse(importID), got.ImportID)
}

func TestDecodeLanding_CommitNeedsImportID(t *testing.T) {
	t.Parallel()
	rec, _, ok := decodeLanding(t, noImportID(t, map[string]any{"dry_run": false}))
	require.False(t, ok)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	p := readProblem(t, rec)
	require.Equal(t, bulkimport.ErrCodeInvalidRequest, p.Error)
	require.Equal(t, map[string][]string{"import_id": {"required"}}, p.Errors)
}

// assumed answers n keys spread over the kinds a Batches chunk assumes: its two link columns
// (products, the manufacturers' suppliers) and its own sheet's earlier chunks.
func assumed(n int) map[string][]string {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf("K%d", i)
	}
	return map[string][]string{"products": keys[:n/3], "suppliers": keys[n/3 : 2*n/3], "batches": keys[2*n/3:]}
}

// The worst chunk is a full Batches chunk: 500 product keys and 500 manufacturer keys (one per
// link column per row) and 500 keys of its own sheet it repeats. The cap fits it exactly.
func TestDecodeLanding_AssumeKeysBounded(t *testing.T) {
	t.Parallel()
	_, got, ok := decodeLanding(t, body(t, 1, map[string]any{"assume_keys": assumed(3 * bulkimport.MaxRows)}))
	require.True(t, ok)
	for _, k := range []bulkimport.Kind{bulkimport.KindProducts, bulkimport.KindSuppliers, bulkimport.KindBatches} {
		require.Len(t, got.AssumeKeys[k], bulkimport.MaxRows, k)
	}

	rec, _, ok := decodeLanding(t, body(t, 1, map[string]any{"assume_keys": assumed(3*bulkimport.MaxRows + 1)}))
	require.False(t, ok)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, map[string][]string{"assume_keys": {"too_many"}}, readProblem(t, rec).Errors)
}

// assume_keys only stands in for rows a dry run of an earlier sheet or chunk passed: a commit links
// against what is really there, so it may not carry them, and a kind outside the list is refused.
func TestDecodeLanding_AssumeKeysAreForDryRunsOfKnownKinds(t *testing.T) {
	t.Parallel()
	for name, over := range map[string]map[string]any{
		"a commit":     {"dry_run": false, "assume_keys": map[string][]string{"suppliers": {"S1"}}},
		"unknown kind": {"assume_keys": map[string][]string{"orders": {"S1"}}},
	} {
		rec, _, ok := decodeLanding(t, body(t, 1, over))
		require.False(t, ok, name)
		require.Equal(t, http.StatusBadRequest, rec.Code, name)
		require.Equal(t, map[string][]string{"assume_keys": {"invalid"}}, readProblem(t, rec).Errors, name)
	}
}

func TestDecodeLanding_KeepsDecodesBounds(t *testing.T) {
	t.Parallel()
	rec, _, ok := decodeLanding(t, body(t, 0, map[string]any{"file_name": " "}))
	require.False(t, ok)
	require.Equal(t, map[string][]string{"file_name": {"required"}, "rows": {"required"}}, readProblem(t, rec).Errors)

	rec, _, ok = decodeLanding(t, body(t, 1, map[string]any{"surprise": 1}))
	require.False(t, ok)
	require.Equal(t, bulkimport.ErrCodeInvalidRequest, readProblem(t, rec).Error)
}

func TestWriteLanded_WireShape(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	bulkimport.WriteLanded(rec, bulkimport.LandingResult{ImportID: minted, Rows: []bulkimport.Landed{
		{Index: 0, SourceKey: "S1", State: bulkimport.StateIncomplete, ID: "r1", MissingFields: completeness.GapsOf(completeness.KindProduct, []string{"hsn_code"}),
			Notes: []completeness.Note{{Field: "gst_rate", Code: "gst_rate_not_active", Original: "12"}}},
		{Index: 1, SourceKey: "B1", State: bulkimport.StateToFix, Reasons: []bulkimport.Reason{{Code: bulkimport.CodeWaitingFor, Ref: &bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "P9"}}}},
		{Index: 2, SourceKey: "S2", State: bulkimport.StateToFix, Reasons: []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "gstin", RecordID: "r7"}}},
	}})
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"import_id":"0190c000-0000-7000-8000-000000000001","results":[
		{"index":0,"source_key":"S1","state":"incomplete","id":"r1","missing_fields":[{"field":"hsn_code","blocks":["quoting","invoicing"]}],"notes":[{"field":"gst_rate","code":"gst_rate_not_active","original":"12"}]},
		{"index":1,"source_key":"B1","state":"to_fix","reasons":[{"code":"waiting_for","ref":{"kind":"products","source_key":"P9"}}]},
		{"index":2,"source_key":"S2","state":"to_fix","reasons":[{"code":"clashes_with","field":"gstin","record_id":"r7"}]}]}`, rec.Body.String())

	rec = httptest.NewRecorder()
	bulkimport.WriteLanded(rec, bulkimport.LandingResult{ImportID: minted})
	require.JSONEq(t, `{"import_id":"0190c000-0000-7000-8000-000000000001","results":[]}`, rec.Body.String())
}

func TestLandingCodes_WireValues(t *testing.T) {
	t.Parallel()
	require.Equal(t, 200, bulkimport.MaxSourceKeyRunes)
	for got, want := range map[string]string{
		bulkimport.CodeDuplicateInWorkbook: "duplicate_in_workbook", bulkimport.CodeClashesWith: "clashes_with",
		bulkimport.CodeWaitingFor: "waiting_for", bulkimport.CodeParentDismissed: "parent_dismissed", bulkimport.CodeNotWhole: "not_whole",
		string(bulkimport.StateCreated): "created", string(bulkimport.StateIncomplete): "incomplete",
		string(bulkimport.StateAlreadyThere): "already_there", string(bulkimport.StateToFix): "to_fix",
		string(bulkimport.KindBatches): "batches", string(bulkimport.KindOpeningBills): "opening_bills",
	} {
		require.Equal(t, want, got)
	}
}

// The workbook kinds land per row; users and leads keep the all-or-nothing contract (ADR 0081).
func TestKind_LandsPerRow(t *testing.T) {
	t.Parallel()
	for _, k := range bulkimport.Kinds() {
		want := k != bulkimport.KindUsers && k != bulkimport.KindLeads
		require.Equal(t, want, k.LandsPerRow(), k)
	}
	require.False(t, bulkimport.Kind("orders").LandsPerRow())
}

func TestLanded_NamesAFieldItsReasonsOrNotesName(t *testing.T) {
	t.Parallel()
	l := bulkimport.Landed{
		Reasons: []bulkimport.Reason{{Code: bulkimport.CodeRequired, Field: "name"}},
		Notes:   []completeness.Note{{Field: "phone", Code: completeness.NoteInvalid}},
	}
	require.True(t, l.Names("name"))
	require.True(t, l.Names("phone"))
	require.False(t, l.Names("city"))
}
