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
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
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

// A refused goods-receipt line answers 422 validation_failed keyed by the line and its member (controller
// rulings 1 and 3, fix round 2).
func TestWriteRefusal_AReceiptLineErrorIsKeyedByTheLine(t *testing.T) {
	t.Parallel()
	for _, le := range []*command.ReceiptLineError{
		{Index: 2, Field: "product_id", Code: command.CodeSupplierKindCannotSupplyMedicine},
		{Index: 0, Field: "manufacturing_licence_number", Code: command.CodeRequired},
	} {
		rec := httptest.NewRecorder()
		writeRefusal(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), httptest.NewRequest(http.MethodPost, "/", http.NoBody),
			le, "post goods receipt")
		var p struct {
			Error  string
			Errors map[string][]string
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || rec.Code != http.StatusUnprocessableEntity || p.Error != "validation_failed" {
			t.Fatalf("status %d body %s (%v), want 422 validation_failed", rec.Code, rec.Body.String(), err)
		}
		key := fmt.Sprintf("lines[%d].%s", le.Index, le.Field)
		if got := p.Errors[key]; len(got) != 1 || got[0] != le.Code {
			t.Fatalf("errors %v, want %s: [%s]", p.Errors, key, le.Code)
		}
	}
}
