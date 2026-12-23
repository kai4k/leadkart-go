//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Hierarchy round 6, I2: an approval and the requester's cancel of the same
// request serialise. After every round the request is either approved WITH its
// grant or cancelled WITHOUT it, and every caller was told the truth.

package ports_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_PermissionRequests_ApproveAndCancelNeverMix(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	x := permission.IdentityPermissions.Inventory.Catalog.Manage
	exec2 := w.Mid(t, "exec2")
	grants := func() int { return strings.Count(w.OverridesOf(t, w.Owner.TenantID, exec2), x+"@") }
	var approvedRounds, cancelledRounds int
	for round := range hosttest.RaceRounds {
		w.Relogin(t, "exec2")
		id := w.SubmitFor(t, "exec2", x)
		res := w.RaceOnce(t,
			w.Call(http.MethodPost, "/api/v1/permission-requests/"+id+"/approve", w.Tok(t, "admin"), ports.ApprovePermissionRequestRequest{DecisionReason: "race"}),
			w.Call(http.MethodPost, "/api/v1/permission-requests/"+id+"/cancel", w.Tok(t, "exec2"), nil))
		hosttest.OnlyStatuses(t, "approve", res[0], http.StatusOK, http.StatusConflict)
		hosttest.OnlyStatuses(t, "cancel", res[1], http.StatusOK, http.StatusConflict, http.StatusUnauthorized)
		state, granted := w.RequestState(t, id), grants()
		switch {
		case state == "approved" && granted == 1 && res[0].Status == http.StatusOK && res[1].Status != http.StatusOK:
			approvedRounds++
		case state == "cancelled" && granted == 0 && res[1].Status == http.StatusOK && res[0].Status != http.StatusOK:
			cancelledRounds++
		default:
			t.Fatalf("round %d: request %s with %d grants; approve answered %d, cancel answered %d: a request is approved with its grant or cancelled without it, and each caller is told which", round, state, granted, res[0].Status, res[1].Status)
		}
		w.ResetGrants(t, "exec2")
		w.CheckInvariants(t, "approve vs cancel")
	}
	t.Logf("approve won %d rounds, cancel won %d rounds", approvedRounds, cancelledRounds)
}
