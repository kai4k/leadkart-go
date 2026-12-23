//go:build integration

// arch-test:no-timeout-needed — every call runs under the fixture's server and the adapter's own deadline
// arch-test:no-synctest — real sockets and a real database
package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_ShareLinks_CreateListRevoke(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPrintFixture(t)
	path := "/api/v1/documents/" + string(hosttest.SampleSlug) + "/" + uuid.NewString() + "/share-links"
	send := func(p string, body any, commandID string) hosttest.HttpResp {
		return f.DoWithHeaders(t, http.MethodPost, p, f.Owner.AccessToken, body, map[string]string{"X-Command-Id": commandID})
	}

	commandID := uuid.NewString()
	first := send(path, map[string]any{}, commandID)
	f.WantStatus(t, "create", first, http.StatusCreated)
	var created documentsports.CreatedShareLinkDto
	require.NoError(t, json.Unmarshal(first.Body, &created))
	assert.Equal(t, "/d/"+created.Token, created.Path)
	replayed := send(path, map[string]any{}, commandID)
	f.WantStatus(t, "replay", replayed, http.StatusCreated)
	// the link's token is a secret: a replay is the stored answer verbatim, which holds the id alone
	assert.JSONEq(t, `{"id":"`+created.ID+`"}`, string(replayed.Body))
	// and what is stored, not only what is replayed, holds no token
	stored := f.StoredAnswer(t, path, f.Owner.AccessToken, commandID, map[string]any{})
	assert.JSONEq(t, `{"id":"`+created.ID+`"}`, string(stored.ResponseBody))
	assert.NotContains(t, string(stored.ResponseBody), created.Token)

	revocations := path + "/" + created.ID + "/revocations"
	commandID = uuid.NewString()
	revoked := send(revocations, map[string]any{"reason": "sent to the wrong party"}, commandID)
	f.WantStatus(t, "revoke", revoked, http.StatusOK)
	f.WantStatus(t, "revoke replay", send(revocations, map[string]any{"reason": "sent to the wrong party"}, commandID), http.StatusOK)

	listed := f.AuthedJSON(t, http.MethodGet, path, f.Owner.AccessToken, nil)
	f.WantStatus(t, "list", listed, http.StatusOK)
	var list documentsports.ShareLinkListDto
	require.NoError(t, json.Unmarshal(listed.Body, &list))
	require.Len(t, list.Items, 1, "a replayed create makes no second link")
	assert.Equal(t, "sent to the wrong party", list.Items[0].RevokeReason)
	assert.NotEmpty(t, list.Items[0].CreatedByName)
	assert.NotEmpty(t, list.Items[0].RevokedByName)
}

func TestHTTP_ShareLinks_OutOfScopeIs404(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPrintFixture(t)
	path := "/api/v1/documents/" + string(hosttest.SampleSlug) + "/" + hosttest.HiddenSource + "/share-links"

	for name, resp := range map[string]hosttest.HttpResp{
		"create": f.AuthedJSON(t, http.MethodPost, path, f.Owner.AccessToken, map[string]any{}),
		"list":   f.AuthedJSON(t, http.MethodGet, path, f.Owner.AccessToken, nil),
		"revoke": f.AuthedJSON(t, http.MethodPost, path+"/"+uuid.NewString()+"/revocations", f.Owner.AccessToken,
			map[string]any{"reason": "x"}),
	} {
		f.WantStatus(t, name, resp, http.StatusNotFound)
		assert.Contains(t, string(resp.Body), "document_not_found", name)
	}
}

// An operator acting inside the company through a session can make a link: the audit row names the
// operator and the session (ADR 0087).
func TestHTTP_ShareLinks_ImpersonatedCreateIsAuditedToTheSession(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPrintFixture(t)
	const operatorID = "0190a000-0000-7000-8000-0000000000e7"
	p := permission.IdentityPermissions
	operator := hosttest.MintOperatorJWTExact(t, f.HTTPFixture, operatorID, []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	opened := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", operator,
		identityports.CreateImpersonationSessionRequest{TargetTenantID: f.Owner.TenantID, Reason: "diagnostic: ticket TICKET-1234", DurationMinutes: 30})
	f.WantStatus(t, "open the session", opened, http.StatusCreated)
	session := hosttest.DecodeInto[identityports.CreateImpersonationSessionResponse](t, opened.Body)
	source := uuid.NewString()

	created := f.DoWithHeaders(t, http.MethodPost, "/api/v1/documents/"+string(hosttest.SampleSlug)+"/"+source+"/share-links",
		session.AccessToken, map[string]any{}, map[string]string{"X-Command-Id": uuid.NewString()})
	f.WantStatus(t, "create under the session", created, http.StatusCreated)

	// the audit is written after the answer
	var rows []hosttest.WriteAuditRow
	require.Eventually(t, func() bool {
		rows = hosttest.WriteAuditRows(t, f.Pool, "POST /api/v1/documents/{kindId}/{sourceId}/share-links", "sourceId", source)
		return len(rows) > 0
	}, 5*time.Second, 50*time.Millisecond, "no audit row")
	require.Len(t, rows, 1)
	assert.Equal(t, audit.ActionAPIWrite, rows[0].Action)
	assert.Equal(t, operatorID, rows[0].ActOperatorID)
	assert.Equal(t, session.SessionID, rows[0].ActSessionID)
}

// A link is as much as a read, so creating one asks for the read permission alone. An operator who is
// only looking into a company (X-Tenant-Id) still cannot make one: the scope is read-only.
func TestHTTP_ShareLinks_ReadOnlyOperatorScopeCannotCreate(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPrintFixture(t)
	path := "/api/v1/documents/" + string(hosttest.SampleSlug) + "/" + uuid.NewString() + "/share-links"

	resp := f.DoWithHeaders(t, http.MethodPost, path, f.MintPlatformToken(t, ""), map[string]any{},
		map[string]string{"X-Tenant-Id": f.Owner.TenantID, "X-Command-Id": uuid.NewString()})

	f.WantStatus(t, "operator scope", resp, http.StatusForbidden)
	assert.Contains(t, string(resp.Body), "tenant_scope_read_only")
}
