//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func DrugLicencesURL(tenantID string) string { return "/api/v1/tenants/" + tenantID + "/drug-licences" }

func (f HTTPFixture) ListLicences(t *testing.T, token, tenantID string) []ports.DrugLicenceDto {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, DrugLicencesURL(tenantID), token, nil)
	require.Equal(t, http.StatusOK, r.Status, "%s", r.Body)
	var l ports.DrugLicenceListResponse
	require.NoError(t, json.Unmarshal(r.Body, &l))
	return l.Items
}

// sendOnceThenReplay sends a write twice under one X-Command-Id: the second answer is the first one replayed.
func (f HTTPFixture) SendOnceThenReplay(t *testing.T, method, path, token, commandID string, body any, status int) HttpResp {
	t.Helper()
	hdr := map[string]string{"X-Command-Id": commandID}
	first := f.DoWithHeaders(t, method, path, token, body, hdr)
	require.Equal(t, status, first.Status, "%s %s: %s", method, path, first.Body)
	second := f.DoWithHeaders(t, method, path, token, body, hdr)
	require.Equal(t, status, second.Status, "%s %s replay: %s", method, path, second.Body)
	require.Equal(t, "true", second.Header.Get("X-Idempotent-Replay"), "%s %s", method, path)
	require.Equal(t, string(first.Body), string(second.Body))
	return first
}
