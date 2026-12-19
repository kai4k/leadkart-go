//go:build integration

// arch-test:no-timeout-needed — every call runs under the fixture's server and the adapter's own deadline
// arch-test:no-synctest — real sockets and a real database
package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
)

func TestE2E_ShareLinks_CreateListRevoke(t *testing.T) {
	f := newPrintFixture(t)
	path := "/api/v1/documents/" + string(sampleSlug) + "/" + uuid.NewString() + "/share-links"
	send := func(p string, body any, commandID string) httpResp {
		return f.doWithHeaders(t, http.MethodPost, p, f.owner.AccessToken, body, map[string]string{"X-Command-Id": commandID})
	}

	commandID := uuid.NewString()
	first := send(path, map[string]any{}, commandID)
	f.wantStatus(t, "create", first, http.StatusCreated)
	var created documentsports.CreatedShareLinkDto
	require.NoError(t, json.Unmarshal(first.body, &created))
	assert.Equal(t, "/d/"+created.Token, created.Path)
	replayed := send(path, map[string]any{}, commandID)
	f.wantStatus(t, "replay", replayed, http.StatusCreated)
	// the link's token is a secret: it is never stored, so the replay answers the id alone
	assert.JSONEq(t, `{"id":"`+created.ID+`"}`, string(replayed.body))
	assert.Empty(t, f.storedAnswersHolding(t, created.Token), "the token was stored")

	revocations := path + "/" + created.ID + "/revocations"
	commandID = uuid.NewString()
	revoked := send(revocations, map[string]any{"reason": "sent to the wrong party"}, commandID)
	f.wantStatus(t, "revoke", revoked, http.StatusOK)
	f.wantStatus(t, "revoke replay", send(revocations, map[string]any{"reason": "sent to the wrong party"}, commandID), http.StatusOK)

	listed := f.authedJSON(t, http.MethodGet, path, f.owner.AccessToken, nil)
	f.wantStatus(t, "list", listed, http.StatusOK)
	var list documentsports.ShareLinkListDto
	require.NoError(t, json.Unmarshal(listed.body, &list))
	require.Len(t, list.Items, 1, "a replayed create makes no second link")
	assert.Equal(t, "sent to the wrong party", list.Items[0].RevokeReason)
	assert.NotEmpty(t, list.Items[0].CreatedByName)
	assert.NotEmpty(t, list.Items[0].RevokedByName)
}

func TestE2E_ShareLinks_OutOfScopeIs404(t *testing.T) {
	f := newPrintFixture(t)
	path := "/api/v1/documents/" + string(sampleSlug) + "/" + hiddenSource + "/share-links"

	for name, resp := range map[string]httpResp{
		"create": f.authedJSON(t, http.MethodPost, path, f.owner.AccessToken, map[string]any{}),
		"list":   f.authedJSON(t, http.MethodGet, path, f.owner.AccessToken, nil),
		"revoke": f.authedJSON(t, http.MethodPost, path+"/"+uuid.NewString()+"/revocations", f.owner.AccessToken,
			map[string]any{"reason": "x"}),
	} {
		f.wantStatus(t, name, resp, http.StatusNotFound)
		assert.Contains(t, string(resp.body), "document_not_found", name)
	}
}

// storedAnswersHolding lists the command ids whose stored answer holds secret.
func (f e2eFixture) storedAnswersHolding(t *testing.T, secret string) []string {
	t.Helper()
	require.NotEmpty(t, secret)
	rows, err := f.Pool.Query(t.Context(),
		`SELECT command_id::text FROM common.command_idempotency WHERE position(convert_to($1, 'UTF8') IN response_body) > 0`, secret)
	require.NoError(t, err)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return ids
}

// A link is as much as a read, so creating one asks for the read permission alone. An operator who is
// only looking into a company (X-Tenant-Id) still cannot make one: the scope is read-only.
func TestE2E_ShareLinks_ReadOnlyOperatorScopeCannotCreate(t *testing.T) {
	f := newPrintFixture(t)
	path := "/api/v1/documents/" + string(sampleSlug) + "/" + uuid.NewString() + "/share-links"

	resp := f.doWithHeaders(t, http.MethodPost, path, f.mintPlatformToken(t, ""), map[string]any{},
		map[string]string{"X-Tenant-Id": f.owner.TenantID, "X-Command-Id": uuid.NewString()})

	f.wantStatus(t, "operator scope", resp, http.StatusForbidden)
	assert.Contains(t, string(resp.body), "tenant_scope_read_only")
}
