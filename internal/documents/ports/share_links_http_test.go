package ports_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/ports"
)

type memberNames struct{}

func (memberNames) MemberNames(_ context.Context, _ tenancy.ID, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		out[id] = "Asha Rao"
	}
	return out, nil
}

func (r routeRig) post(t *testing.T, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer x")
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	return rec
}

// open reads a token through the public handler on a mux of its own, without the signed-in rig.
func (r routeRig) open(t *testing.T, token string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/shared-documents/{shareTokenId}",
		ports.SharedDocumentHandler(slog.New(slog.DiscardHandler), r.app, rigClock))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/shared-documents/"+token, nil))
	return rec
}

// rigClock is the one time the share-link rig runs at.
func rigClock() time.Time { return time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC) }

var sharer = []string{"orders.invoices.read", "orders.orders.read_all"}

func shareLinksPath() string { return "/api/v1/documents/invoice/" + uuid.NewString() + "/share-links" }

func TestShareLinks_CreateOpenListRevoke(t *testing.T) {
	t.Parallel()

	rig := newRouteRig(scopedLoader{}, sharer...)
	path := shareLinksPath()

	rec := rig.post(t, path, `{}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var created ports.CreatedShareLinkDto
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	assert.Equal(t, "/d/"+created.Token, created.Path)
	assert.Equal(t, rigClock().AddDate(0, 0, 7), created.ExpiresAt)

	opened := rig.open(t, created.Token)
	require.Equal(t, http.StatusOK, opened.Code, opened.Body.String())
	assert.Equal(t, "%PDF-1", opened.Body.String())
	assert.Equal(t, "application/pdf", opened.Header().Get("Content-Type"))
	assert.Equal(t, `inline; filename="INV-24-25-1.pdf"`, opened.Header().Get("Content-Disposition"))
	assert.Equal(t, "private, no-store", opened.Header().Get("Cache-Control"))
	assert.Equal(t, "no-referrer", opened.Header().Get("Referrer-Policy"))
	assert.Equal(t, "noindex", opened.Header().Get("X-Robots-Tag"))

	revoked := rig.post(t, path+"/"+created.ID+"/revocations", `{"reason":"wrong party"}`)
	require.Equal(t, http.StatusOK, revoked.Code, revoked.Body.String())
	assert.Contains(t, revoked.Body.String(), `"revoke_reason":"wrong party"`)

	listed := rig.get(t, path)
	require.Equal(t, http.StatusOK, listed.Code, listed.Body.String())
	var list ports.ShareLinkListDto
	require.NoError(t, json.Unmarshal(listed.Body.Bytes(), &list))
	require.Len(t, list.Items, 1)
	assert.Equal(t, "share", list.Items[0].Variant)
	assert.Equal(t, "Asha Rao", list.Items[0].CreatedByName)
	assert.NotNil(t, list.Items[0].RevokedAt)
	assert.NotContains(t, listed.Body.String(), created.Token)

	for name, token := range map[string]string{"revoked": created.Token, "malformed": "x"} {
		gone := rig.open(t, token)
		require.Equal(t, http.StatusNotFound, gone.Code, name)
		assert.Contains(t, gone.Body.String(), "shared_document_not_found", name)
	}

	again := rig.post(t, path+"/"+created.ID+"/revocations", `{"reason":"again"}`)
	require.Equal(t, http.StatusConflict, again.Code, again.Body.String())
	assert.Contains(t, again.Body.String(), "already_revoked")
}

func TestShareLinks_Refusals(t *testing.T) {
	t.Parallel()

	path := shareLinksPath()
	cases := []struct {
		name   string
		loader scopedLoader
		perms  []string
		path   string
		body   string
		status int
		want   string
	}{
		{name: "out of scope", perms: sharer[:1], path: path, body: `{}`, status: 404, want: "document_not_found"},
		{name: "no read permission", perms: sharer[1:], path: path, body: `{}`, status: 403, want: "forbidden"},
		{name: "ttl too long", perms: sharer, path: path, body: `{"expires_in_days":31}`, status: 422, want: "expires_in_days"},
		{name: "ttl zero", perms: sharer, path: path, body: `{"expires_in_days":0}`, status: 422, want: "expires_in_days"},
		{name: "unknown variant", perms: sharer, path: path, body: `{"variant":"x"}`, status: 422, want: "variant"},
		{name: "unknown field", perms: sharer, path: path, body: `{"days":1}`, status: 400, want: "invalid_body"},
		{
			name: "unknown link", perms: sharer, path: path + "/" + uuid.NewString() + "/revocations",
			body: `{"reason":"wrong party"}`, status: 404, want: "share_link_not_found",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rec := newRouteRig(tc.loader, tc.perms...).post(t, tc.path, tc.body)

			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), tc.want)
		})
	}
}

func TestShareLinks_RevokeNeedsAReason(t *testing.T) {
	t.Parallel()

	rig := newRouteRig(scopedLoader{}, sharer...)
	path := shareLinksPath()
	var created ports.CreatedShareLinkDto
	require.NoError(t, json.Unmarshal(rig.post(t, path, `{}`).Body.Bytes(), &created))

	rec := rig.post(t, path+"/"+created.ID+"/revocations", `{"reason":""}`)

	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "reason")
}
