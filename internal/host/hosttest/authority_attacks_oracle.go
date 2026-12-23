//go:build integration

package hosttest

import (
	"testing"
)

// vExecToken logs the victim tenant's member in.
func (w *AttackWorld) VExecToken(t *testing.T) string {
	t.Helper()
	return w.F.LoginToken(t, w.VExec.Email, w.VExec.Password)
}
