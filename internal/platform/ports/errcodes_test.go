package ports

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// Every refusal a chunk or an approval can meet has its own answer, never a 500.
func TestWriteUploadFault_AnswersWhatTheUploadRefuses(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err    error
		status int
		code   string
	}{
		"approved":         {contactupload.ErrAlreadyApproved, http.StatusConflict, ErrCodeAlreadyApproved},
		"another staff":    {contactupload.ErrNotUploader, http.StatusConflict, ErrCodeUploadNotYours},
		"first chunk race": {contactupload.ErrExists, http.StatusConflict, ErrCodeWriteConflict},
		"unknown":          {contactupload.ErrNotFound, http.StatusNotFound, ErrCodeUploadNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			if !writeUploadFault(rec, tc.err) {
				t.Fatalf("no answer for %v", tc.err)
			}
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
				t.Fatalf("%v answered %d %s, want %d %s", tc.err, rec.Code, rec.Body.String(), tc.status, tc.code)
			}
		})
	}
}

// Every refusal a catalogue change can meet has its own answer, never a 500.
func TestCatalogueFault_AnswersWhatTheCatalogueRefuses(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err    error
		status int
		code   string
	}{
		"unknown lead":       {platformlead.ErrNotFound, http.StatusNotFound, ErrCodeLeadNotFound},
		"limit below buyers": {platformlead.ErrLimitBelowBuyers, http.StatusConflict, ErrCodeLimitBelowBuyers},
		"unlisted twice":     {command.ErrAlreadyUnlisted, http.StatusConflict, ErrCodeAlreadyUnlisted},
		"listed twice":       {command.ErrAlreadyListed, http.StatusConflict, ErrCodeAlreadyListed},
		"do not contact":     {unverifiedcontact.ErrDoNotContact, http.StatusConflict, ErrCodeDoNotContact},
		"unknown tier":       {command.ErrTierNotFound, http.StatusNotFound, ErrCodeTierNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
			catalogueFault(rec, r, slog.New(slog.DiscardHandler), "change", tc.err)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
				t.Fatalf("%v answered %d %s, want %d %s", tc.err, rec.Code, rec.Body.String(), tc.status, tc.code)
			}
		})
	}
}
