package ports

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

// A credit or money write's field refusal answers like orders' (httpanswer.WriteInputRefusal): 422
// validation_failed with errors[field] = [code], a text past its limit its own field-named code. A bare class
// refusal keeps its class code, and the document classes (a bill) keep theirs.
func TestRefusals_MoneyFieldRefusalsNameTheirField(t *testing.T) {
	t.Parallel()
	notes := func(base error) error {
		_, err := fieldcheck.Text(base, "notes", strings.Repeat("x", 6), 5, true)
		return err
	}
	lineText := func(base error) error {
		_, err := fieldcheck.Text(base, "lines[0].description", strings.Repeat("x", 6), 5, false)
		return err
	}
	for _, tc := range []struct {
		name         string
		err          error
		code         string
		field, value string
	}{
		{"payment amount", fieldcheck.Positive(payment.ErrInvalid, "amount_paise", 0), errCodeValidationFailed, "amount_paise", "too_small"},
		{"payment reference", fieldcheck.Invalid(payment.ErrInvalid, "reference", "required", "reference required"), errCodeValidationFailed, "reference", "required"},
		{"application amount", fieldcheck.Positive(creditapplication.ErrInvalid, "amount_paise", -1), errCodeValidationFailed, "amount_paise", "too_small"},
		{"application source id", fieldcheck.UUID(creditapplication.ErrInvalid, "source_id", "nope"), errCodeValidationFailed, "source_id", "invalid_id"},
		{"opening amount", fieldcheck.Positive(openingpayable.ErrInvalid, "amount_paise", 0), errCodeValidationFailed, "amount_paise", "too_small"},
		{"debit note reason", fieldcheck.Invalid(debitnote.ErrInvalid, "reason", "required", "reason required"), errCodeValidationFailed, "reason", "required"},
		{"payment notes too long", notes(payment.ErrInvalid), "notes_too_long", "", ""},
		{"debit-note line description too long", lineText(debitnote.ErrInvalid), errCodeValidationFailed, "lines[0].description", "too_long"},
		{"bare payment class", fmt.Errorf("%w: something", payment.ErrInvalid), "invalid_payment", "", ""},
		{"bill field keeps its class", fieldcheck.Positive(bill.ErrInvalid, "amount_paise", 0), "invalid_bill", "", ""},
	} {
		rec := httptest.NewRecorder()
		writeRefusal(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil),
			fmt.Errorf("op: %w", tc.err), "test")
		var got struct {
			Error  string              `json:"error"`
			Errors map[string][]string `json:"errors"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s: %d %q: %v", tc.name, rec.Code, rec.Body.String(), err)
		}
		if rec.Code != http.StatusUnprocessableEntity || got.Error != tc.code {
			t.Fatalf("%s: %d %s, want 422 %s", tc.name, rec.Code, rec.Body.String(), tc.code)
		}
		if tc.field == "" {
			if len(got.Errors) != 0 {
				t.Fatalf("%s: errors %v, want none", tc.name, got.Errors)
			}
			continue
		}
		if len(got.Errors) != 1 || len(got.Errors[tc.field]) != 1 || got.Errors[tc.field][0] != tc.value {
			t.Fatalf("%s: errors %v, want %s: [%s]", tc.name, got.Errors, tc.field, tc.value)
		}
	}
}
