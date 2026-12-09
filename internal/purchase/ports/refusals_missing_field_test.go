package ports

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/completenesshttp"
)

// A purchase line for a product imported without a GST rate answers the one missing_field problem
// (preflight H2), never a 500.
func TestWriteRefusal_AMissingFieldIsTheOneProblem(t *testing.T) {
	t.Parallel()
	gap := &completeness.MissingError{Kind: completeness.KindProduct, RecordID: "p1", RecordName: "Imported",
		Field: "gst_rate", Action: completeness.ActionPurchasing}
	rec := httptest.NewRecorder()
	writeRefusal(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), httptest.NewRequest(http.MethodPost, "/", http.NoBody),
		fmt.Errorf("stamp line: %w", gap), "create bill")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	var p struct{ Error string }
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || p.Error != completenesshttp.ErrCodeMissingField {
		t.Fatalf("error %q (%v), want %q", p.Error, err, completenesshttp.ErrCodeMissingField)
	}
}
