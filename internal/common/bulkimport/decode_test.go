package bulkimport_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
)

// row is a kind's row as the tests send it: strict like every kind's row struct.
type row struct {
	Email string `json:"email"`
}

const importID = "3f9a2f1e-6d3c-4b7a-9a51-2c1f0e8d7b64"

// body is a request body with n rows and the given top-level members over the valid defaults.
func body(t *testing.T, n int, over map[string]any) string {
	t.Helper()
	rows := make([]row, n)
	for i := range rows {
		rows[i] = row{Email: "p" + strings.Repeat("x", i%3) + "@example.com"}
	}
	m := map[string]any{"dry_run": true, "import_id": importID, "file_name": "team.xlsx", "last_chunk": false, "rows": rows}
	for k, v := range over {
		m[k] = v
	}
	b, err := json.Marshal(m)
	require.NoError(t, err)
	return string(b)
}

// problem is the RFC 9457 body the tests read back.
type problem struct {
	Error  string              `json:"error"`
	Status int                 `json:"status"`
	Errors map[string][]string `json:"errors"`
}

func readProblem(t *testing.T, rec *httptest.ResponseRecorder) problem {
	t.Helper()
	require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
	var p problem
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	return p
}

func TestDecode_Bounds(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		body   func(t *testing.T) string
		errors map[string][]string // nil = no field errors expected
		ok     bool
		rows   int
	}{
		{name: "no rows", body: func(t *testing.T) string { return body(t, 0, nil) }, errors: map[string][]string{"rows": {"required"}}},
		{name: "rows null", body: func(t *testing.T) string { return body(t, 1, map[string]any{"rows": nil}) }, errors: map[string][]string{"rows": {"required"}}},
		{name: "501 rows", body: func(t *testing.T) string { return body(t, 501, nil) }, errors: map[string][]string{"rows": {"too_many"}}},
		{name: "zero import id", body: func(t *testing.T) string { return body(t, 1, map[string]any{"import_id": uuid.Nil.String()}) }, errors: map[string][]string{"import_id": {"required"}}},
		{name: "no import id", body: func(*testing.T) string { return `{"file_name":"a.csv","rows":[{"email":"a@b.c"}]}` }, errors: map[string][]string{"import_id": {"required"}}},
		{name: "256-rune file name", body: func(t *testing.T) string {
			return body(t, 1, map[string]any{"file_name": strings.Repeat("é", 256)})
		}, errors: map[string][]string{"file_name": {"too_long"}}},
		{name: "blank file name", body: func(t *testing.T) string { return body(t, 1, map[string]any{"file_name": "   "}) }, errors: map[string][]string{"file_name": {"required"}}},
		{name: "file name with an override", body: func(t *testing.T) string {
			return body(t, 1, map[string]any{"file_name": "team\u202exslx.csv"})
		}, errors: map[string][]string{"file_name": {"invalid_characters"}}},
		{name: "every field at once", body: func(t *testing.T) string {
			return body(t, 0, map[string]any{"import_id": uuid.Nil.String(), "file_name": ""})
		}, errors: map[string][]string{"rows": {"required"}, "import_id": {"required"}, "file_name": {"required"}}},
		{name: "unknown top-level field", body: func(t *testing.T) string { return body(t, 1, map[string]any{"tenant_id": "x"}) }},
		{name: "unknown row field", body: func(t *testing.T) string {
			return body(t, 1, map[string]any{"rows": []map[string]string{{"email": "a@b.c", "role": "x"}}})
		}},
		{name: "not JSON", body: func(*testing.T) string { return `{"rows":` }},
		{name: "two JSON values", body: func(t *testing.T) string { return body(t, 1, nil) + `{}` }},
		{name: "import id not a UUID", body: func(t *testing.T) string { return body(t, 1, map[string]any{"import_id": "nope"}) }},
		{name: "255-rune file name", body: func(t *testing.T) string {
			return body(t, 1, map[string]any{"file_name": strings.Repeat("é", 255)})
		}, ok: true, rows: 1},
		{name: "500 rows", body: func(t *testing.T) string { return body(t, 500, nil) }, ok: true, rows: 500},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/users/bulk", strings.NewReader(tt.body(t)))
			got, ok := bulkimport.Decode[row](rec, req)
			require.Equal(t, tt.ok, ok)
			if tt.ok {
				require.Len(t, got.Rows, tt.rows)
				require.Equal(t, uuid.MustParse(importID), got.ImportID)
				require.True(t, got.DryRun)
				return
			}
			require.Equal(t, http.StatusBadRequest, rec.Code)
			p := readProblem(t, rec)
			require.Equal(t, bulkimport.ErrCodeInvalidRequest, p.Error)
			require.Equal(t, http.StatusBadRequest, p.Status)
			require.Equal(t, tt.errors, p.Errors)
		})
	}
}

func TestDecode_TrimsTheFileNameAndKeepsTheFlags(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body(t, 2, map[string]any{"file_name": "  Team list.xlsx ", "dry_run": false, "last_chunk": true})))
	got, ok := bulkimport.Decode[row](rec, req)
	require.True(t, ok)
	require.Equal(t, "Team list.xlsx", got.FileName)
	require.False(t, got.DryRun)
	require.True(t, got.LastChunk)
	require.Equal(t, []row{{Email: "p@example.com"}, {Email: "px@example.com"}}, got.Rows)
}

func TestDecode_BodyOverLimitIs413(t *testing.T) {
	t.Parallel()
	const limit = 1 << 20
	prefix := `{"rows":[{"email":"`
	raw := prefix + strings.Repeat("a", limit+1-len(prefix))
	require.Len(t, raw, limit+1)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/users/bulk", strings.NewReader(raw))
	req.Body = http.MaxBytesReader(rec, req.Body, limit)
	_, ok := bulkimport.Decode[row](rec, req)
	require.False(t, ok)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	p := readProblem(t, rec)
	require.Equal(t, bulkimport.ErrCodeTooLarge, p.Error)
	require.Equal(t, "import_chunk_too_large", p.Error)
	require.Equal(t, http.StatusRequestEntityTooLarge, p.Status)
}

// Review M6: Decode bounds the body itself (defence in depth), even on a route that forgot the
// chain's limit.
func TestDecode_BoundsTheBodyWithoutTheChain(t *testing.T) {
	t.Parallel()
	prefix := `{"rows":[{"email":"`
	raw := prefix + strings.Repeat("a", httpmw.DefaultMaxBodyBytes+1-len(prefix))
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/users/bulk", strings.NewReader(raw))
	_, ok := bulkimport.Decode[row](rec, req)
	require.False(t, ok)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	require.Equal(t, bulkimport.ErrCodeTooLarge, readProblem(t, rec).Error)
}

func TestKinds_ClosedList(t *testing.T) {
	t.Parallel()
	require.Equal(t, []bulkimport.Kind{"suppliers", "products", "batches", "users", "leads", "customer_accounts", "opening_bills"}, bulkimport.Kinds())
	for _, k := range bulkimport.Kinds() {
		got, ok := bulkimport.ParseKind(string(k))
		require.True(t, ok, k)
		require.Equal(t, k, got)
	}
	for _, s := range []string{"orders", "", "Users", " users"} {
		_, ok := bulkimport.ParseKind(s)
		require.False(t, ok, s)
	}
	// Kinds answers a copy: a caller cannot change the closed list.
	ks := bulkimport.Kinds()
	ks[0] = "orders"
	require.Equal(t, bulkimport.KindSuppliers, bulkimport.Kinds()[0])
}

func TestCodes_WireValues(t *testing.T) {
	t.Parallel()
	require.Equal(t, 500, bulkimport.MaxRows)
	require.Equal(t, 255, bulkimport.MaxFileNameRunes)
	for got, want := range map[string]string{
		bulkimport.ErrCodeChunkRefused: "import_chunk_refused", bulkimport.ErrCodeRateLimited: "import_rate_limited",
		bulkimport.ErrCodeTooLarge: "import_chunk_too_large", bulkimport.ErrCodeInvalidRequest: "import_request_invalid",
		bulkimport.ErrCodeConflict: "import_conflict", bulkimport.ErrCodeCommandIDRequired: "import_command_id_required",
		bulkimport.CommandIDField: "X-Command-Id", bulkimport.CodeRequired: "required", bulkimport.CodeTooLong: "too_long",
		bulkimport.CodeInvalid: "invalid", bulkimport.CodeDuplicateInImport: "duplicate_in_import", bulkimport.CodeTooMany: "too_many",
	} {
		require.Equal(t, want, got)
	}
}
