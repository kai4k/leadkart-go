package ports

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/commercesettings"
)

func TestWriteCommandError_MapsEachRefusalToItsStatusAndCode(t *testing.T) {
	t.Parallel()
	badLabel := commercepolicy.CheckScheduleClassLabel("").Err()
	for _, tc := range []struct {
		err    error
		status int
		body   string
	}{
		{&commercesettings.VersionConflictError{Current: 2}, http.StatusConflict, `"current_version":2`},
		{&commercesettings.TaxManageRequiredError{Keys: []string{"gst.rates"}}, http.StatusForbidden, "company_settings.tax.manage for: gst.rates"},
		{&commercesettings.ManageRequiredError{Keys: []string{"doc.invoice_prefix"}}, http.StatusForbidden, "company_settings.manage for: doc.invoice_prefix"},
		{commercesettings.ErrGSTRateNotFound, http.StatusNotFound, ErrCodeNotFound},
		{commercesettings.ErrScheduleClassNotFound, http.StatusNotFound, ErrCodeNotFound},
		{commercesettings.ErrScheduleClassNameTaken, http.StatusConflict, ErrCodeScheduleClassNameTaken},
		{badLabel, http.StatusUnprocessableEntity, ErrCodeValidationFailed},
		{errors.New("database gone"), http.StatusInternalServerError, ErrCodeInternalError},
	} {
		rec := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/", http.NoBody)
		writeCommandError(rec, r, slog.New(slog.DiscardHandler), "save", tc.err)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.body) {
			t.Errorf("%v: %d %s; want %d with %s", tc.err, rec.Code, rec.Body, tc.status, tc.body)
		}
		if strings.Contains(rec.Body.String(), "database gone") {
			t.Error("an internal error's text reached the caller")
		}
	}
}

// Path ids go through the one canonical-id function: any valid spelling parses
// to the same UUID; a padded, wrapped or nil id is a 400 (uuid.Parse alone
// accepts " <uuid> " because it strips the first and last byte of 38 characters).
func TestParsePathUUID_Canonical(t *testing.T) {
	t.Parallel()
	const canon = "0190a000-0000-7000-8000-0000000000ab"
	for _, in := range []string{canon, "0190A000-0000-7000-8000-0000000000AB", "urn:uuid:" + canon, "{" + canon + "}"} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		r.SetPathValue("rateId", in)
		got, ok := parsePathUUID(httptest.NewRecorder(), r, "rateId")
		if !ok || got.String() != canon {
			t.Errorf("parsePathUUID(%q) = %v, %v; want %q, true", in, got, ok, canon)
		}
	}
	for _, in := range []string{" " + canon + " ", " " + canon, canon + "\n", "x" + canon + "y", "00000000-0000-0000-0000-000000000000", ""} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		r.SetPathValue("rateId", in)
		rec := httptest.NewRecorder()
		if _, ok := parsePathUUID(rec, r, "rateId"); ok || rec.Code != http.StatusBadRequest {
			t.Errorf("parsePathUUID(%q): ok=%v status=%d, want false 400", in, ok, rec.Code)
		}
	}
}
