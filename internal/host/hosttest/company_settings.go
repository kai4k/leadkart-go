//go:build integration

package hosttest

import (
	"encoding/json"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

const (
	CsSettings = "/api/v1/company/commerce-settings"
	CsHistory  = "/api/v1/company/commerce-settings/history"
	CsRates    = "/api/v1/company/gst-rates"
)

// csPatch is the PATCH body: changes keyed group then setting.
func CsPatch(expected int64, reason string, changes map[string]map[string]any) map[string]any {
	return map[string]any{"expected_version": expected, "reason": reason, "changes": changes}
}

func CsDecode[T any](t *testing.T, r HttpResp, wantStatus int) T {
	t.Helper()
	var out T
	if r.Status != wantStatus {
		t.Fatalf("status %d body %s, want %d", r.Status, r.Body, wantStatus)
	}
	if err := json.Unmarshal(r.Body, &out); err != nil {
		t.Fatalf("decode %s: %v", r.Body, err)
	}
	return out
}

// csFieldErrors returns the errors{field:[code]} map of a refusal.
func CsFieldErrors(t *testing.T, r HttpResp) map[string][]string {
	t.Helper()
	var e struct {
		Errors map[string][]string `json:"errors"`
	}
	if err := json.Unmarshal(r.Body, &e); err != nil {
		t.Fatalf("decode %s: %v", r.Body, err)
	}
	return e.Errors
}

// csTokenAt mints a token for the registered tenant's admin person at the given
// rank holding exactly perms, so a rank below the Administrator tier can be
// shown to hold a company_settings grant that is inert.
func CsTokenAt(t *testing.T, f HTTPFixture, reg RegisteredTenant, rank int, perms ...string) string {
	t.Helper()
	session, stamp := identitytest.Session(t, f.Pool, reg.PersonID, tenancy.ID(reg.TenantID))
	tok, err := f.Issuer.Issue(jwt.IssueArgs{
		PersonID: reg.PersonID, TenantID: reg.TenantID, TenantSlug: reg.Slug, MembershipID: reg.MembershipID,
		SecurityStamp: stamp, Permissions: perms, Rank: &rank,
		FamilyID: session,
	})
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}
	return tok
}
