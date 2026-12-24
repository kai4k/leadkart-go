//go:build integration

package hosttest

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// switchCompany posts the switch with the access token of the session switched from.
func (f HTTPFixture) SwitchCompany(t *testing.T, token, membershipID string) HttpResp {
	t.Helper()
	return f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/company-switches", token, ports.SwitchCompanyRequest{MembershipID: membershipID})
}
