//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.

package main

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
)

const filesURL = "/api/v1/files"

// memoryObjects is the object store of the e2e: the real one needs a bucket, and what is proven here
// is the HTTP surface.
type memoryObjects struct {
	mu      sync.Mutex
	objects map[string][]byte
}

var _ documentsapp.ObjectStore = (*memoryObjects)(nil)

func (m *memoryObjects) Put(_ context.Context, key string, body []byte, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.objects[key]; ok {
		return documentsapp.ErrObjectExists
	}
	m.objects[key] = bytes.Clone(body)
	return nil
}

func (m *memoryObjects) Get(_ context.Context, key string) (io.ReadCloser, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	body, ok := m.objects[key]
	if !ok {
		return nil, 0, documentsapp.ErrObjectNotFound
	}
	return io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
}

func (m *memoryObjects) CheckRetention(context.Context, int) error { return nil }

// newFilesFixture serves the tree behind the real public chain (the body cap and the idempotency
// inbox are what an upload passes), with the documents module on an in-memory object store.
func newFilesFixture(t *testing.T) (e2eFixture, *memoryObjects) {
	t.Helper()
	pool := startWiredPostgresForHTTP(t)
	cfg := config.Defaults()
	cfg.JWT = config.JWTConfig{KeyID: "test-k1", SigningKey: "0123456789abcdef0123456789abcdef"}
	cfg.HTTP.TrustedProxies = "127.0.0.0/8"
	cfg.RateLimit.Login = config.RouteLimit{PerMinute: 60000, Burst: 1000}
	cfg.Identity.StaffMfa = config.StaffMfaOptional
	wiring, err := wireIdentity(newHostDeps(pool, newTestHybridCache(t), nil, time.Now), cfg)
	if err != nil {
		t.Fatalf("wireIdentity: %v", err)
	}
	mw, err := buildPublicChain(cfg, silentLogger(), idempotency.NewPostgresStore(pool), wiring.Issuer, time.Now, nil)
	if err != nil {
		t.Fatalf("buildPublicChain: %v", err)
	}
	store := &memoryObjects{objects: map[string][]byte{}}
	documents, err := wireDocuments(config.DocumentsConfig{}, depsOf(pool, time.Now), store)
	require.NoError(t, err)
	srv := httptest.NewServer(mw(newServer(silentLogger(), wiring.App, wirePlatform(depsOf(pool, time.Now)), wireInventory(depsOf(pool, nil)), wireCrm(depsOf(pool, time.Now)),
		wireTasks(depsOf(pool, nil)), wireDispatch(depsOf(pool, nil)), wireOrders(depsOf(pool, nil)), wireNotifications(depsOf(pool, nil)), wireCompanySettings(depsOf(pool, nil)),
		wiring.Issuer, wiring.StampValidator,
		withAudit(audit.NewWriter(pool, silentLogger(), time.Now), silentLogger(), otel.GetMeterProvider(), time.Now),
		withDocuments(documents))))
	t.Cleanup(srv.Close)
	return e2eFixture{URL: srv.URL, Issuer: wiring.Issuer, Pool: pool, app: wiring.App, persons: wiring.Persons, stamps: wiring.StampCache}, store
}

// uploadForm is one multipart upload; reusing it sends the same bytes, boundary included.
type uploadForm struct {
	body        []byte
	contentType string
}

func newUploadForm(t *testing.T, purpose string, picture []byte) uploadForm {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("purpose", purpose); err != nil {
		t.Fatalf("write purpose: %v", err)
	}
	part, err := mw.CreateFormFile("file", "logo.png")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(picture); err != nil {
		t.Fatalf("write picture: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close form: %v", err)
	}
	return uploadForm{body: buf.Bytes(), contentType: mw.FormDataContentType()}
}

func (f e2eFixture) upload(t *testing.T, token, commandID string, form uploadForm) httpResp {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.URL+filesURL, bytes.NewReader(form.body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", form.contentType)
	req.Header.Set("Authorization", "Bearer "+token)
	if commandID != "" {
		req.Header.Set("X-Command-Id", commandID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", filesURL, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return httpResp{status: resp.StatusCode, body: body, header: resp.Header}
}

func smallPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 8, 4))); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// kept is how many pictures reached the object store: one per accepted upload.
func (m *memoryObjects) kept() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.objects)
}

func TestE2E_Files_UploadReadContent(t *testing.T) {
	t.Parallel()
	f, store := newFilesFixture(t)
	owner := f.registerAndLogin(t, "files-flow")
	form := newUploadForm(t, "letterhead_logo", smallPNG(t))
	commandID := uuid.NewString()

	first := f.upload(t, owner.AccessToken, commandID, form)
	f.wantStatus(t, filesURL, first, http.StatusCreated)
	id := decodeInto[documentsports.CreatedDto](t, first.body).ID

	replay := f.upload(t, owner.AccessToken, commandID, form)
	f.wantStatus(t, filesURL, replay, http.StatusCreated)
	if got := decodeInto[documentsports.CreatedDto](t, replay.body).ID; got != id {
		t.Fatalf("replay answers id %s, want %s", got, id)
	}
	if n := store.kept(); n != 1 {
		t.Fatalf("files stored = %d, want 1", n)
	}

	meta := f.authedJSON(t, http.MethodGet, filesURL+"/"+id, owner.AccessToken, nil)
	f.wantStatus(t, "file metadata", meta, http.StatusOK)

	content := f.authedJSON(t, http.MethodGet, filesURL+"/"+id+"/contents", owner.AccessToken, nil)
	f.wantStatus(t, "file content", content, http.StatusOK)
	if got := content.header.Get("Content-Type"); got != "image/png" {
		t.Errorf("content type = %q, want image/png", got)
	}
	if _, err := png.Decode(bytes.NewReader(content.body)); err != nil {
		t.Errorf("content is not a PNG: %v", err)
	}
}

func TestE2E_Files_TooLargeAndWrongType(t *testing.T) {
	t.Parallel()
	f, store := newFilesFixture(t)
	owner := f.registerAndLogin(t, "files-bad")
	big := newUploadForm(t, "letterhead_logo", make([]byte, 3<<19))

	// With and without X-Command-Id: the chain's idempotency inbox and the handler refuse alike.
	for _, commandID := range []string{"", uuid.NewString()} {
		r := f.upload(t, owner.AccessToken, commandID, big)
		f.wantStatus(t, filesURL, r, http.StatusRequestEntityTooLarge)
		if got := decodeInto[struct {
			Code string `json:"error"`
		}](t, r.body).Code; got != documentsports.ErrCodeFileTooLarge {
			t.Errorf("command %q: code = %q, want %q", commandID, got, documentsports.ErrCodeFileTooLarge)
		}
	}

	gif := f.upload(t, owner.AccessToken, "", newUploadForm(t, "signature", []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")))
	f.wantStatus(t, filesURL, gif, http.StatusUnprocessableEntity)
	if got := decodeInto[struct {
		Errors map[string][]string `json:"errors"`
	}](t, gif.body).Errors["file"]; len(got) != 1 || got[0] != "unsupported_type" {
		t.Errorf("errors.file = %v, want [unsupported_type]", got)
	}
	if n := store.kept(); n != 0 {
		t.Errorf("files stored = %d, want 0", n)
	}
}

func TestE2E_Files_OtherCompanyIs404(t *testing.T) {
	t.Parallel()
	f, _ := newFilesFixture(t)
	owner := f.registerAndLogin(t, "files-a")
	other := f.registerAndLogin(t, "files-b")
	r := f.upload(t, owner.AccessToken, "", newUploadForm(t, "letterhead_logo", smallPNG(t)))
	f.wantStatus(t, filesURL, r, http.StatusCreated)
	id := decodeInto[documentsports.CreatedDto](t, r.body).ID

	for _, path := range []string{filesURL + "/" + id, filesURL + "/" + id + "/contents"} {
		got := f.authedJSON(t, http.MethodGet, path, other.AccessToken, nil)
		if got.status != http.StatusNotFound {
			t.Errorf("GET %s as another company: status = %d, want 404 (%s)", path, got.status, got.body)
		}
	}
}

func TestE2E_Files_PurposePermissions(t *testing.T) {
	t.Parallel()
	f, _ := newFilesFixture(t)
	owner := f.registerAndLogin(t, "files-perm")
	r := f.upload(t, owner.AccessToken, "", newUploadForm(t, "letterhead_logo", smallPNG(t)))
	f.wantStatus(t, filesURL, r, http.StatusCreated)
	id := decodeInto[documentsports.CreatedDto](t, r.body).ID

	reader := csTokenAt(t, f, owner, 1, permission.IdentityPermissions.CompanySettings.Read)
	refused := f.upload(t, reader, "", newUploadForm(t, "letterhead_logo", smallPNG(t)))
	if refused.status != http.StatusForbidden {
		t.Errorf("upload with read only: status = %d, want 403 (%s)", refused.status, refused.body)
	}
	got := f.authedJSON(t, http.MethodGet, filesURL+"/"+id+"/contents", reader, nil)
	f.wantStatus(t, "file content", got, http.StatusOK)
}
