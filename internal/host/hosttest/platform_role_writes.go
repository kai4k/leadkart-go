//go:build integration

package hosttest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
)

// asCompanyHdr marks a request that must reach the server exactly as the company caller sent it.
var AsCompanyHdr = map[string]string{"X-HTTP-As-Company": "1"}

var platformRoleWrite = regexp.MustCompile(`^/api/v1/roles(/[^/?]+(/(permissions(/grant|/revoke)?|parent|deactivate|reactivate))?)?(\?.*)?$`)

func IsPlatformRoleWrite(method, path string) bool {
	if method == http.MethodGet || method == http.MethodHead || !platformRoleWrite.MatchString(path) {
		return false
	}
	return true
}

// tokenFacts reads the claims a test token carries (no verification: the server does that).
func tokenFacts(token string) (tenantID string, platform, impersonating bool) {
	tenantID, platform, impersonating, _ = roleTokenClaims(token)
	return tenantID, platform, impersonating
}

// tokenClaims is [tokenFacts] plus the permissions the token carries.
func roleTokenClaims(token string) (tenantID string, platform, impersonating bool, perms []string) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", false, false, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false, false, nil
	}
	var c struct {
		Permissions []string        `json:"permission"`
		TenantID    string          `json:"tenant_id"`
		IsPlatform  bool            `json:"is_platform"`
		Act         json.RawMessage `json:"act"`
	}
	if json.Unmarshal(raw, &c) != nil {
		return "", false, false, nil
	}
	return c.TenantID, c.IsPlatform, len(c.Act) > 0 && string(c.Act) != "null", c.Permissions
}

var roleOperatorMu sync.Mutex

var roleOperatorToken = map[*jwt.Issuer]string{}

// roleOperator is the platform operator token that writes roles in this fixture's companies,
// minted once per fixture.
func (f HTTPFixture) roleOperator(t *testing.T) string {
	t.Helper()
	roleOperatorMu.Lock()
	defer roleOperatorMu.Unlock()
	op, ok := roleOperatorToken[f.Issuer]
	if !ok {
		p := permission.IdentityPermissions
		op = MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.RolesView, p.Platform.RolesManage}, false)
		roleOperatorToken[f.Issuer] = op
	}
	return op
}

// asPlatformForRoleWrite swaps a company token for the platform operator that reaches that company.
func (f HTTPFixture) asPlatformForRoleWrite(t *testing.T, method, path, token string, headers map[string]string) (string, map[string]string) {
	t.Helper()
	if !IsPlatformRoleWrite(method, path) || headers["X-HTTP-As-Company"] != "" || headers["X-Tenant-Id"] != "" || token == "" {
		return token, headers
	}
	tenantID, platform, impersonating, perms := roleTokenClaims(token)
	if tenantID == "" || platform || impersonating {
		return token, headers
	}
	// Only a caller the route gate used to let through is written as the platform: one holding
	// tenant.admin or an explicit role-management grant. A plain member keeps its own refusal.
	p := permission.IdentityPermissions
	if !slices.ContainsFunc(perms, func(n string) bool {
		return n == p.Meta.TenantAdmin || permission.IsPlatformManagedRole(n)
	}) {
		return token, headers
	}
	op := f.roleOperator(t)
	out := map[string]string{"X-Tenant-Id": tenantID}
	for k, v := range headers {
		out[k] = v
	}
	return op, out
}

// roleWrite makes a role write the way the platform reaches a company (see [asPlatformForRoleWrite]).
// Scenario set-up uses it; a test that means the company caller sends the request itself and gets the
// route gate's 403.
func (f HTTPFixture) RoleWrite(t *testing.T, method, path, token string, body any) HttpResp {
	t.Helper()
	op, hdr := f.asPlatformForRoleWrite(t, method, path, token, nil)
	return f.DoWithHeaders(t, method, path, op, body, hdr)
}

// callRoleWrite is [attackWorld.call] for a role write: the racer is the platform operator that reaches
// the company, resolved up front (the swap needs the test handle).
func (w *AttackWorld) CallRoleWrite(t *testing.T, method, path, tok string, body any) ReqFn {
	t.Helper()
	opTok, hdr := w.F.asPlatformForRoleWrite(t, method, path, tok, nil)
	return func(ctx context.Context) (HttpResp, error) { return w.F.TryDo(ctx, method, path, opTok, body, hdr) }
}
