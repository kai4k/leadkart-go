package ports

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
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
