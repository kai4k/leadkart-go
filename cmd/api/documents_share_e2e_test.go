//go:build integration

// arch-test:no-timeout-needed — every call runs under the fixture's server and the adapter's own deadline
// arch-test:no-synctest — real sockets and a real database
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// storedAnswer is what the idempotency table holds for one command: read through the production
// store, scoped by the production caller keyer, for the body tryDo sends.
func (f e2eFixture) storedAnswer(t *testing.T, path, token, commandID string, body any) idempotency.Record {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	sent := &bytes.Buffer{}
	require.NoError(t, json.NewEncoder(sent).Encode(body))
	stored, err := idempotency.NewPostgresStore(f.Pool).Get(t.Context(), authn.IdempotencyCallerKeyer(f.Issuer)(req),
		uuid.MustParse(commandID), sha256.Sum256(sent.Bytes()))
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, stored.ResponseStatus, "no stored answer for the command")
	return stored
}

func TestE2E_ShareLinks_CreateListRevoke(t *testing.T) {
	t.Parallel()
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
	// the link's token is a secret: a replay is the stored answer verbatim, which holds the id alone
	assert.JSONEq(t, `{"id":"`+created.ID+`"}`, string(replayed.body))
	// and what is stored, not only what is replayed, holds no token
	stored := f.storedAnswer(t, path, f.owner.AccessToken, commandID, map[string]any{})
	assert.JSONEq(t, `{"id":"`+created.ID+`"}`, string(stored.ResponseBody))
	assert.NotContains(t, string(stored.ResponseBody), created.Token)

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
	t.Parallel()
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

// An operator acting inside the company through a session can make a link: the audit row names the
// operator and the session (ADR 0087).
func TestE2E_ShareLinks_ImpersonatedCreateIsAuditedToTheSession(t *testing.T) {
	t.Parallel()
	f := newPrintFixture(t)
	const operatorID = "0190a000-0000-7000-8000-0000000000e7"
	p := permission.IdentityPermissions
	operator := mintOperatorJWTExact(t, f.e2eFixture, operatorID, []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	opened := f.authedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", operator,
		identityports.CreateImpersonationSessionRequest{TargetTenantID: f.owner.TenantID, Reason: "diagnostic: ticket TICKET-1234", DurationMinutes: 30})
	f.wantStatus(t, "open the session", opened, http.StatusCreated)
	session := decodeInto[identityports.CreateImpersonationSessionResponse](t, opened.body)
	source := uuid.NewString()

	created := f.doWithHeaders(t, http.MethodPost, "/api/v1/documents/"+string(sampleSlug)+"/"+source+"/share-links",
		session.AccessToken, map[string]any{}, map[string]string{"X-Command-Id": uuid.NewString()})
	f.wantStatus(t, "create under the session", created, http.StatusCreated)

	// the audit is written after the answer
	var rows []writeAuditRow
	require.Eventually(t, func() bool {
		rows = writeAuditRows(t, f.pool, "POST /api/v1/documents/{kindId}/{sourceId}/share-links", "sourceId", source)
		return len(rows) > 0
	}, 5*time.Second, 50*time.Millisecond, "no audit row")
	require.Len(t, rows, 1)
	assert.Equal(t, audit.ActionAPIWrite, rows[0].Action)
	assert.Equal(t, operatorID, rows[0].ActOperatorID)
	assert.Equal(t, session.SessionID, rows[0].ActSessionID)
}

// A link is as much as a read, so creating one asks for the read permission alone. An operator who is
// only looking into a company (X-Tenant-Id) still cannot make one: the scope is read-only.
func TestE2E_ShareLinks_ReadOnlyOperatorScopeCannotCreate(t *testing.T) {
	t.Parallel()
	f := newPrintFixture(t)
	path := "/api/v1/documents/" + string(sampleSlug) + "/" + uuid.NewString() + "/share-links"

	resp := f.doWithHeaders(t, http.MethodPost, path, f.mintPlatformToken(t, ""), map[string]any{},
		map[string]string{"X-Tenant-Id": f.owner.TenantID, "X-Command-Id": uuid.NewString()})

	f.wantStatus(t, "operator scope", resp, http.StatusForbidden)
	assert.Contains(t, string(resp.body), "tenant_scope_read_only")
}
