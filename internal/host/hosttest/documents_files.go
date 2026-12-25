//go:build integration

package hosttest

import (
	"bytes"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/host"
)

const FilesURL = "/api/v1/files"

// newFilesFixture serves the tree behind the real public chain (the body cap and the idempotency
// inbox are what an upload passes), with the documents module.
func NewFilesFixture(t *testing.T) HTTPFixture {
	t.Helper()
	pool := StartWiredPostgresForHTTP(t)
	cfg := config.Defaults()
	cfg.JWT = config.JWTConfig{KeyID: "test-k1", SigningKey: "0123456789abcdef0123456789abcdef"}
	cfg.HTTP.TrustedProxies = "127.0.0.0/8"
	cfg.RateLimit.Login = config.RouteLimit{PerMinute: 60000, Burst: 1000}
	cfg.Identity.StaffMfa = config.StaffMfaOptional
	wiring, err := host.WireIdentity(host.NewDeps(pool, NewTestHybridCache(t), nil, time.Now), cfg)
	if err != nil {
		t.Fatalf("wireIdentity: %v", err)
	}
	mw, err := host.BuildPublicChain(cfg, SilentLogger(), idempotency.NewPostgresStore(pool), wiring.Issuer, time.Now, nil)
	if err != nil {
		t.Fatalf("buildPublicChain: %v", err)
	}
	documents, err := host.WireDocuments(DepsOf(pool, time.Now))
	require.NoError(t, err)
	srv := httptest.NewServer(mw(host.NewServer(SilentLogger(), wiring.App, host.WirePlatform(DepsOf(pool, time.Now)), host.WireInventory(DepsOf(pool, nil)), host.WireCrm(DepsOf(pool, time.Now)),
		host.WireTasks(DepsOf(pool, nil)), host.WireDispatch(DepsOf(pool, nil)), host.WireOrders(DepsOf(pool, nil)), host.WireNotifications(DepsOf(pool, nil)), host.WireCompanySettings(DepsOf(pool, nil)),
		wiring.Issuer, wiring.StampValidator,
		host.WithAudit(audit.NewWriter(pool, SilentLogger(), time.Now), SilentLogger(), otel.GetMeterProvider(), time.Now),
		host.WithDocuments(documents), host.WithPeople(host.WirePeople(DepsOf(pool, time.Now))))))
	t.Cleanup(srv.Close)
	return HTTPFixture{URL: srv.URL, Issuer: wiring.Issuer, Pool: pool, App: wiring.App, Persons: wiring.Persons, Stamps: wiring.StampCache}
}

// uploadForm is one multipart upload; reusing it sends the same bytes, boundary included.
type uploadForm struct {
	body        []byte
	contentType string
}

func NewUploadForm(t *testing.T, purpose string, picture []byte) uploadForm {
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

func (f HTTPFixture) Upload(t *testing.T, token, commandID string, form uploadForm) HttpResp {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.URL+FilesURL, bytes.NewReader(form.body))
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
		t.Fatalf("POST %s: %v", FilesURL, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return HttpResp{Status: resp.StatusCode, Body: body, Header: resp.Header}
}

func SmallPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 8, 4))); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}
