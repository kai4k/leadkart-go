package ports_test

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file/filetest"
	"github.com/leadkart/leadkart-go/internal/documents/ports"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
)

type filesRig struct {
	mux    *http.ServeMux
	stored archive
	tenant string
}

// newFilesRig serves the file routes to a caller holding permissions, over the files already in shared.
func newFilesRig(shared *filetest.FakeRepository, store archive, tenant string, permissions ...string) filesRig {
	a := app.Application{}
	rank := permission.AdminTierRank
	a.Commands.UploadFile = command.NewUploadFileHandler(shared, store, time.Now,
		func() file.ID { return file.ID(uuid.NewString()) })
	a.Queries.GetFile = query.NewGetFileHandler(shared)
	a.Queries.FileContent = query.NewFileContentHandler(shared, store)
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.DiscardHandler), a, claimsVerifier{claims: &jwt.Claims{
		TenantID: tenant, MembershipID: uuid.NewString(), FamilyID: uuid.NewString(),
		Permissions: permissions, SecurityStamp: "s", Rank: &rank, RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()},
	}}, stubStampValidator{})
	return filesRig{mux: mux, stored: store, tenant: tenant}
}

func (r filesRig) upload(t *testing.T, raw []byte) *httptest.ResponseRecorder {
	t.Helper()
	return r.post(t, "/api/v1/files", "letterhead_logo", raw)
}

func (r filesRig) post(t *testing.T, path, purpose string, raw []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	require.NoError(t, form.WriteField("purpose", purpose))
	part, err := form.CreateFormFile("file", "logo.png")
	require.NoError(t, err)
	_, err = part.Write(raw)
	require.NoError(t, err)
	require.NoError(t, form.Close())
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, &body)
	req.Header.Set("Authorization", "Bearer x")
	req.Header.Set("Content-Type", form.FormDataContentType())
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	return rec
}

func smallPNG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 4, 4))))
	return b.Bytes()
}

func TestFiles_RefusesAnOversizedOrUnsupportedPictureAndKeepsNothing(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	rig := newFilesRig(filetest.NewFakeRepository(), archive{objects: map[string][]byte{}}, uuid.NewString(), p.CompanySettings.Manage)

	big := rig.upload(t, make([]byte, ports.UploadBodyLimit+1))
	require.Equal(t, http.StatusRequestEntityTooLarge, big.Code, big.Body.String())
	require.Contains(t, big.Body.String(), ports.ErrCodeFileTooLarge)

	gif := rig.upload(t, []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"))
	require.Equal(t, http.StatusUnprocessableEntity, gif.Code, gif.Body.String())
	require.Contains(t, gif.Body.String(), `"file":["unsupported_type"]`)
	require.Empty(t, rig.stored.objects)
}

// The idempotency inbox refuses an over-limit body before the handler and asks for this answer.
func TestFiles_AnswerOversizedSpeaksOnlyForTheUploadRoute(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	upload := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/files", nil)
	require.True(t, ports.AnswerOversized(rec, upload))
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	require.Contains(t, rec.Body.String(), ports.ErrCodeFileTooLarge)

	other := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/orders", nil)
	require.False(t, ports.AnswerOversized(httptest.NewRecorder(), other))
}

func TestFiles_ReadingSettingsShowsAPictureButDoesNotUpload(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	files, store, tenant := filetest.NewFakeRepository(), archive{objects: map[string][]byte{}}, uuid.NewString()
	manager := newFilesRig(files, store, tenant, p.CompanySettings.Manage)
	created := manager.upload(t, smallPNG(t))
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())

	var id ports.CreatedDto
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &id))

	reader := newFilesRig(files, store, tenant, p.CompanySettings.Read)
	refused := reader.upload(t, smallPNG(t))
	require.Equal(t, http.StatusForbidden, refused.Code, refused.Body.String())

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/files/"+id.ID+"/contents", nil)
	req.Header.Set("Authorization", "Bearer x")
	content := httptest.NewRecorder()
	reader.mux.ServeHTTP(content, req)
	require.Equal(t, http.StatusOK, content.Code, content.Body.String())
	require.Equal(t, "image/png", content.Header().Get("Content-Type"))
}

func TestFiles_AnEmployeeDocumentHasItsOwnUploadAndIsNotServed(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	rig := newFilesRig(filetest.NewFakeRepository(), archive{objects: map[string][]byte{}}, uuid.NewString(),
		p.CompanySettings.Manage, p.Users.Employment.Manage)
	pdf := []byte("%PDF-1.7\n%%EOF")

	refused := rig.post(t, "/api/v1/files", "employee_document", pdf)
	require.Equal(t, http.StatusUnprocessableEntity, refused.Code, refused.Body.String())
	require.Contains(t, refused.Body.String(), `"purpose":["use_employee_document_upload"]`)

	created := rig.post(t, "/api/v1/files/employee-documents", "", pdf)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var id ports.CreatedDto
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &id))

	for _, path := range []string{"/api/v1/files/" + id.ID, "/api/v1/files/" + id.ID + "/contents"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer x")
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, req)
		require.Equal(t, http.StatusNotFound, rec.Code, path)
		require.Contains(t, rec.Body.String(), ports.ErrCodeFileNotFound)
	}
}
