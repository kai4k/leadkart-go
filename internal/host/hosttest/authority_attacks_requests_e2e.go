//go:build integration

package hosttest

import (
	"net/http"
	"testing"
)

// submitFor submits a request as a persona and returns its id; it fails the test
// when the request is refused.
func (w *AttackWorld) SubmitFor(t *testing.T, who, perm string) string {
	t.Helper()
	// An approval rotates the requester's stamp and the api evicts the cached stamp at
	// once (round 12, ADR 0068 D12), so a persona approved earlier holds a stale token:
	// sign in again, as the BFF's silent refresh would.
	w.Relogin(t, who)
	r, id := w.F.RequestElevation(t, w.Tok(t, who), perm)
	if r.Status != http.StatusCreated {
		t.Fatalf("%s submits %s: %d %s", who, perm, r.Status, r.Body)
	}
	w.watched = append(w.watched, id)
	return id
}
