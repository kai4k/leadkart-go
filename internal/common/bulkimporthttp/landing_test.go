package bulkimporthttp_test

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
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
)

// minted is the id the tests' factory mints for a dry run without one.
var minted = uuid.MustParse("0190c000-0000-7000-8000-000000000001")

func mint() uuid.UUID { return minted }

func decodeLanding(t *testing.T, b string) (*httptest.ResponseRecorder, bulkimport.LandingRequest[row], bool) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/purchase/suppliers/bulk", strings.NewReader(b))
	got, ok := bulkimporthttp.DecodeLanding[row](rec, req, mint)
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

// taken answers n values an earlier chunk took, each with the key of the row that took it.
func taken(n int) map[string]string {
	out := make(map[string]string, n)
	for i := range n {
		out[bulkimport.TakenValue("phone", fmt.Sprintf("+91980000%04d", i))] = fmt.Sprintf("C%d", i)
	}
	return out
}

// assume_taken carries the values earlier chunks of the import took, on a dry run and on a commit alike
// (the commit names the earlier row beside the record it finds): at most one per row of a full chunk.
func TestDecodeLanding_AssumeTakenBounded(t *testing.T) {
	t.Parallel()
	for _, dry := range []bool{true, false} {
		_, got, ok := decodeLanding(t, body(t, 1, map[string]any{"dry_run": dry, "assume_taken": taken(bulkimport.MaxAssumeTaken)}))
		require.True(t, ok, "dry run %v", dry)
		require.Len(t, got.AssumeTaken, bulkimport.MaxAssumeTaken)
	}

	rec, _, ok := decodeLanding(t, body(t, 1, map[string]any{"assume_taken": taken(bulkimport.MaxAssumeTaken + 1)}))
	require.False(t, ok)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, map[string][]string{"assume_taken": {"too_many"}}, readProblem(t, rec).Errors)
}

// A taken value names a row by its source key: an empty value, or a key no row can carry, is refused.
func TestDecodeLanding_AssumeTakenNamesRowsByTheirKeys(t *testing.T) {
	t.Parallel()
	for name, over := range map[string]map[string]string{
		"empty value": {"": "C1"},
		"empty key":   {bulkimport.TakenValue("phone", "+919800000001"): " "},
		"long key":    {bulkimport.TakenValue("phone", "+919800000001"): strings.Repeat("k", bulkimport.MaxSourceKeyRunes+1)},
		"NUL key":     {bulkimport.TakenValue("phone", "+919800000001"): "C\x001"},
	} {
		rec, _, ok := decodeLanding(t, body(t, 1, map[string]any{"assume_taken": over}))
		require.False(t, ok, name)
		require.Equal(t, http.StatusBadRequest, rec.Code, name)
		require.Equal(t, map[string][]string{"assume_taken": {"invalid"}}, readProblem(t, rec).Errors, name)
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
	bulkimporthttp.WriteLanded(rec, bulkimport.LandingResult{ImportID: minted, Rows: []bulkimport.Landed{
		{Index: 0, SourceKey: "S1", State: bulkimport.StateIncomplete, ID: "r1", MissingFields: completeness.GapsOf(completeness.KindProduct, []string{"hsn_code"}),
			Notes: []completeness.Note{{Field: "gst_rate", Code: "gst_rate_not_active", Original: "12"}}},
		{Index: 1, SourceKey: "B1", State: bulkimport.StateToFix, Reasons: []bulkimport.Reason{{Code: bulkimport.CodeWaitingFor, Ref: &bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "P9"}}}},
		{Index: 2, SourceKey: "S2", State: bulkimport.StateToFix, Reasons: []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "gstin", RecordID: "r7",
			Ref: &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: "S1"}}}},
		{Index: 3, SourceKey: "S3", State: bulkimport.StateCreated, ID: "r3", Takes: []string{`gstin:"07ABCDE1234F1Z5"`}},
	}})
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"import_id":"0190c000-0000-7000-8000-000000000001","results":[
		{"index":0,"source_key":"S1","state":"incomplete","id":"r1","missing_fields":[{"field":"hsn_code","blocks":["quoting","invoicing"]}],"notes":[{"field":"gst_rate","code":"gst_rate_not_active","original":"12"}]},
		{"index":1,"source_key":"B1","state":"to_fix","reasons":[{"code":"waiting_for","ref":{"kind":"products","source_key":"P9"}}]},
		{"index":2,"source_key":"S2","state":"to_fix","reasons":[{"code":"clashes_with","field":"gstin","ref":{"kind":"suppliers","source_key":"S1"},"record_id":"r7"}]},
		{"index":3,"source_key":"S3","state":"created","id":"r3","takes":["gstin:\"07ABCDE1234F1Z5\""]}]}`, rec.Body.String())

	rec = httptest.NewRecorder()
	bulkimporthttp.WriteLanded(rec, bulkimport.LandingResult{ImportID: minted})
	require.JSONEq(t, `{"import_id":"0190c000-0000-7000-8000-000000000001","results":[]}`, rec.Body.String())
}

// A taken value has its own bound (bulkimport.MaxTakenValueBytes), not only the body's: over it is too_long.
func TestDecodeLanding_AssumeTakenValuesAreBounded(t *testing.T) {
	t.Parallel()
	at := strings.Repeat("v", bulkimport.MaxTakenValueBytes)
	_, got, ok := decodeLanding(t, body(t, 1, map[string]any{"assume_taken": map[string]string{at: "C1"}}))
	require.True(t, ok)
	require.Contains(t, got.AssumeTaken, at)

	rec, _, ok := decodeLanding(t, body(t, 1, map[string]any{"assume_taken": map[string]string{at + "v": "C1"}}))
	require.False(t, ok)
	require.Equal(t, map[string][]string{"assume_taken": {"too_long"}}, readProblem(t, rec).Errors)
}
