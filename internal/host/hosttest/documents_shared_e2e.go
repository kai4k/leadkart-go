//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
)

const SharedDocuments = "/api/v1/shared-documents/"

// sharedLink makes a link to one printed sample as the owner and answers it with its revocations path.
func (f printFixture) SharedLink(t *testing.T) (documentsports.CreatedShareLinkDto, string) {
	t.Helper()
	path := "/api/v1/documents/" + string(SampleSlug) + "/" + uuid.NewString() + "/share-links"
	r := f.DoWithHeaders(t, http.MethodPost, path, f.Owner.AccessToken, map[string]any{}, map[string]string{"X-Command-Id": uuid.NewString()})
	f.WantStatus(t, "create", r, http.StatusCreated)
	var created documentsports.CreatedShareLinkDto
	require.NoError(t, json.Unmarshal(r.Body, &created))
	return created, path + "/" + created.ID + "/revocations"
}

// opened is the public read, by a caller with no session, from the client address.
func (f printFixture) Opened(t *testing.T, token, client string) HttpResp {
	t.Helper()
	return f.DoWithHeaders(t, http.MethodGet, SharedDocuments+token, "", nil, map[string]string{"X-Forwarded-For": client})
}
