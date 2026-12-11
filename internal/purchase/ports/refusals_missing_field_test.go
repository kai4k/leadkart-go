package ports

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/completenesshttp"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// A purchase line for a product imported without a GST rate answers the one missing_field problem
// (preflight H2), never a 500.
func TestWriteRefusal_AMissingFieldIsTheOneProblem(t *testing.T) {
	t.Parallel()
	gap := &completeness.MissingError{Kind: completeness.KindProduct, RecordID: "p1", RecordName: "Imported",
		Field: "gst_rate", Action: completeness.ActionPurchasing}
	rec := httptest.NewRecorder()
	writeRefusal(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody),
		fmt.Errorf("stamp line: %w", gap), "create bill")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	var p struct{ Error string }
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || p.Error != completenesshttp.ErrCodeMissingField {
		t.Fatalf("error %q (%v), want %q", p.Error, err, completenesshttp.ErrCodeMissingField)
	}
}

// A refused order or goods-receipt line answers 422 validation_failed keyed by the line and its member (controller
// rulings 1 and 3, fix round 2).
func TestWriteRefusal_ALineErrorIsKeyedByTheLine(t *testing.T) {
	t.Parallel()
	for _, le := range []*command.LineError{
		{Index: 2, Field: "item_id", Code: command.CodeSupplierKindCannotSupplyMedicine},
		{Index: 0, Field: "manufacturing_licence_number", Code: "required"},
		{Index: 1, Field: "manufacturer_name", Code: "too_long"},
	} {
		rec := httptest.NewRecorder()
		writeRefusal(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody),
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

// A supplier made or edited without a licence its kind needs answers 422 validation_failed keyed by each
// missing licence (review N-m3): the form marks the fields without reading the message.
func TestWriteRefusal_ALicenceRequiredNamesEachField(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	writeRefusal(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody),
		fmt.Errorf("create supplier: %w", &supplier.LicenceRequiredError{Fields: []string{"drug_licence", "mfg_licence"}}), "create supplier")
	var p struct {
		Error  string
		Errors map[string][]string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || rec.Code != http.StatusUnprocessableEntity || p.Error != "validation_failed" {
		t.Fatalf("status %d body %s (%v), want 422 validation_failed", rec.Code, rec.Body.String(), err)
	}
	want := map[string][]string{"drug_licence": {"licence_required"}, "mfg_licence": {"licence_required"}}
	if diff := cmp.Diff(want, p.Errors); diff != "" {
		t.Fatalf("errors (-want +got):\n%s", diff)
	}
}
