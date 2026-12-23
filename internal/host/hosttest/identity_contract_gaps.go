//go:build integration

package hosttest

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// overridesOfUser reads GET /users/{id} and returns the member's overrides, or nil
// when the caller was not shown any.
func (w *AttackWorld) OverridesFor(t *testing.T, tok, id string) *ports.UserPermissionOverridesDto {
	t.Helper()
	return w.F.GetUser(t, tok, id).PermissionOverrides
}
