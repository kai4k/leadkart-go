//go:build integration

// arch-test:no-timeout-needed — every call runs under the fixture's server and the adapter's own deadline
// arch-test:no-synctest — real sockets and a real database
package ports_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

func TestHTTP_Documents_RenderTestKind(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPrintFixture(t)
	owner, down := f.Owner, f.Down

	printOf := func(path string) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodGet, "/api/v1/documents/"+path, owner.AccessToken, nil)
	}
	archived := uuid.NewString()

	first := printOf(string(hosttest.SampleSlug) + "/" + archived)
	f.WantStatus(t, "first print", first, http.StatusOK)
	require.Equal(t, "application/pdf", first.Header.Get("Content-Type"))
	require.Equal(t, `inline; filename="S-`+archived+`.pdf"`, first.Header.Get("Content-Disposition"))
	require.Equal(t, "%PDF-1.7 sample", string(first.Body))

	unknown := printOf("nope/" + archived)
	f.WantStatus(t, "unknown kind", unknown, http.StatusNotFound)
	require.Contains(t, string(unknown.Body), "document_not_found")

	down.Store(true)
	again := printOf(string(hosttest.SampleSlug) + "/" + archived)
	f.WantStatus(t, "archived copy", again, http.StatusOK)
	require.Equal(t, first.Body, again.Body)

	fresh := printOf(string(hosttest.SampleSlug) + "/" + uuid.NewString())
	f.WantStatus(t, "renderer down", fresh, http.StatusServiceUnavailable)
	require.Equal(t, "5", fresh.Header.Get("Retry-After"))
	require.Contains(t, string(fresh.Body), "renderer_unavailable")
}
