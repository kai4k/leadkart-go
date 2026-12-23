//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.

package ports_test

import (
	"bytes"
	"image/png"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

var _ documentsapp.ObjectStore = (*hosttest.MemoryObjects)(nil)

func TestHTTP_Files_UploadReadContent(t *testing.T) {
	t.Parallel()
	f, store := hosttest.NewFilesFixture(t)
	owner := f.RegisterAndLogin(t, "files-flow")
	form := hosttest.NewUploadForm(t, "letterhead_logo", hosttest.SmallPNG(t))
	commandID := uuid.NewString()

	first := f.Upload(t, owner.AccessToken, commandID, form)
	f.WantStatus(t, hosttest.FilesURL, first, http.StatusCreated)
	id := hosttest.DecodeInto[documentsports.CreatedDto](t, first.Body).ID

	replay := f.Upload(t, owner.AccessToken, commandID, form)
	f.WantStatus(t, hosttest.FilesURL, replay, http.StatusCreated)
	if got := hosttest.DecodeInto[documentsports.CreatedDto](t, replay.Body).ID; got != id {
		t.Fatalf("replay answers id %s, want %s", got, id)
	}
	if n := store.Kept(); n != 1 {
		t.Fatalf("files stored = %d, want 1", n)
	}

	meta := f.AuthedJSON(t, http.MethodGet, hosttest.FilesURL+"/"+id, owner.AccessToken, nil)
	f.WantStatus(t, "file metadata", meta, http.StatusOK)

	content := f.AuthedJSON(t, http.MethodGet, hosttest.FilesURL+"/"+id+"/contents", owner.AccessToken, nil)
	f.WantStatus(t, "file content", content, http.StatusOK)
	if got := content.Header.Get("Content-Type"); got != "image/png" {
		t.Errorf("content type = %q, want image/png", got)
	}
	if _, err := png.Decode(bytes.NewReader(content.Body)); err != nil {
		t.Errorf("content is not a PNG: %v", err)
	}
}

func TestHTTP_Files_TooLargeAndWrongType(t *testing.T) {
	t.Parallel()
	f, store := hosttest.NewFilesFixture(t)
	owner := f.RegisterAndLogin(t, "files-bad")
	big := hosttest.NewUploadForm(t, "letterhead_logo", make([]byte, 3<<19))

	// With and without X-Command-Id: the chain's idempotency inbox and the handler refuse alike.
	for _, commandID := range []string{"", uuid.NewString()} {
		r := f.Upload(t, owner.AccessToken, commandID, big)
		f.WantStatus(t, hosttest.FilesURL, r, http.StatusRequestEntityTooLarge)
		if got := hosttest.DecodeInto[struct {
			Code string `json:"error"`
		}](t, r.Body).Code; got != documentsports.ErrCodeFileTooLarge {
			t.Errorf("command %q: code = %q, want %q", commandID, got, documentsports.ErrCodeFileTooLarge)
		}
	}

	gif := f.Upload(t, owner.AccessToken, "", hosttest.NewUploadForm(t, "signature", []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")))
	f.WantStatus(t, hosttest.FilesURL, gif, http.StatusUnprocessableEntity)
	if got := hosttest.DecodeInto[struct {
		Errors map[string][]string `json:"errors"`
	}](t, gif.Body).Errors["file"]; len(got) != 1 || got[0] != "unsupported_type" {
		t.Errorf("errors.file = %v, want [unsupported_type]", got)
	}
	if n := store.Kept(); n != 0 {
		t.Errorf("files stored = %d, want 0", n)
	}
}

func TestHTTP_Files_OtherCompanyIs404(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewFilesFixture(t)
	owner := f.RegisterAndLogin(t, "files-a")
	other := f.RegisterAndLogin(t, "files-b")
	r := f.Upload(t, owner.AccessToken, "", hosttest.NewUploadForm(t, "letterhead_logo", hosttest.SmallPNG(t)))
	f.WantStatus(t, hosttest.FilesURL, r, http.StatusCreated)
	id := hosttest.DecodeInto[documentsports.CreatedDto](t, r.Body).ID

	for _, path := range []string{hosttest.FilesURL + "/" + id, hosttest.FilesURL + "/" + id + "/contents"} {
		got := f.AuthedJSON(t, http.MethodGet, path, other.AccessToken, nil)
		if got.Status != http.StatusNotFound {
			t.Errorf("GET %s as another company: status = %d, want 404 (%s)", path, got.Status, got.Body)
		}
	}
}

func TestHTTP_Files_PurposePermissions(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewFilesFixture(t)
	owner := f.RegisterAndLogin(t, "files-perm")
	r := f.Upload(t, owner.AccessToken, "", hosttest.NewUploadForm(t, "letterhead_logo", hosttest.SmallPNG(t)))
	f.WantStatus(t, hosttest.FilesURL, r, http.StatusCreated)
	id := hosttest.DecodeInto[documentsports.CreatedDto](t, r.Body).ID

	reader := hosttest.CsTokenAt(t, f, owner, 1, permission.IdentityPermissions.CompanySettings.Read)
	refused := f.Upload(t, reader, "", hosttest.NewUploadForm(t, "letterhead_logo", hosttest.SmallPNG(t)))
	if refused.Status != http.StatusForbidden {
		t.Errorf("upload with read only: status = %d, want 403 (%s)", refused.Status, refused.Body)
	}
	got := f.AuthedJSON(t, http.MethodGet, hosttest.FilesURL+"/"+id+"/contents", reader, nil)
	f.WantStatus(t, "file content", got, http.StatusOK)
}
