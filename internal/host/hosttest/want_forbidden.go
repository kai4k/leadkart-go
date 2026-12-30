//go:build integration

package hosttest

import (
	"testing"
)

func (f HTTPFixture) WantForbidden(t *testing.T, what string, r HttpResp, status int, code string) {
	t.Helper()
	if r.Status != status || DecodeError(t, r.Body).Error != code {
		t.Errorf("%s: %d %s, want %d %s", what, r.Status, r.Body, status, code)
	}
}
