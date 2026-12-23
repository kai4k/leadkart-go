//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

const (
	BulkContactsPath = "/api/v1/platform/unverified-contacts/bulk"
	UploadsPath      = "/api/v1/platform/contact-uploads"
)

// sendChunk posts one chunk of an upload as token; commandID is sent as X-Command-Id when not empty.
func (f PlatformHTTP) SendChunk(t *testing.T, token string, importID uuid.UUID, dry bool, commandID string, rows ...command.ImportContactRow) HttpResp {
	t.Helper()
	var hdr map[string]string
	if commandID != "" {
		hdr = map[string]string{"X-Command-Id": commandID}
	}
	return f.Id.DoWithHeaders(t, http.MethodPost, BulkContactsPath, token,
		bulkimport.Request[command.ImportContactRow]{DryRun: dry, ImportID: importID, FileName: "april.xlsx", LastChunk: true, Rows: rows}, hdr)
}

func (f PlatformHTTP) UploadOf(t *testing.T, token string, id uuid.UUID) platformports.ContactUploadDto {
	t.Helper()
	r := f.Id.AuthedJSON(t, http.MethodGet, UploadsPath+"/"+id.String(), token, nil)
	var d platformports.ContactUploadDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &d) != nil {
		t.Fatalf("get upload: %d %s", r.Status, r.Body)
	}
	return d
}
