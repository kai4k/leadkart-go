//go:build integration

package hosttest

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func (f HTTPFixture) SwitchOff(t *testing.T, token, membershipID string) HttpResp {
	t.Helper()
	return f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+membershipID+"/switch-offs", token, ports.SwitchOffUserRequest{Reason: "on long leave"})
}
