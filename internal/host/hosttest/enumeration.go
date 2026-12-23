//go:build integration

package hosttest

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// loginSurface is what a client can observe of one failed login.
type loginSurface struct {
	Status     int
	code       string
	RetryAfter string
}

func (f HTTPFixture) FailedLogins(t *testing.T, emailAddr string, n int) []loginSurface {
	t.Helper()
	out := make([]loginSurface, 0, n)
	for range n {
		resp := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{
			Email: emailAddr, Password: "Wrong-Password-1!", DeviceLabel: "enum",
		})
		out = append(out, loginSurface{
			Status:     resp.Status,
			code:       DecodeError(t, resp.Body).Error,
			RetryAfter: resp.Header.Get("Retry-After"),
		})
	}
	return out
}
