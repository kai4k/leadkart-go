//go:build integration

package hosttest

import (
	"net/http"
	"testing"
)

// assertOperatorRows is [attackWorld.assertGrouped] for rows whose status 0 means
// "any 4xx": the header-less requests land in the operator's own tenant, where the
// member ids do not exist (404) or the gate refuses (403).
func (w *AttackWorld) AssertOperatorRows(t *testing.T, rows []Attack) {
	t.Helper()
	var strict, loose []Attack
	for _, a := range rows {
		if a.Status == 0 {
			loose = append(loose, a)
		} else {
			strict = append(strict, a)
		}
	}
	w.AssertGrouped(t, strict)
	// arch-test:serial — the loose rows share the world snapshot with the strict ones above.
	t.Run("header-less requests", func(t *testing.T) {
		before := w.Snapshot(t)
		for _, a := range loose {
			r := w.F.DoWithHeaders(t, a.Method, a.Path, a.Tok, a.Body, nil)
			if r.Status != http.StatusForbidden && r.Status != http.StatusNotFound && r.Status != http.StatusBadRequest && r.Status != http.StatusUnprocessableEntity {
				t.Errorf("[%s %s] %s %s without a scope header: %d %s, want a refusal", a.Who, a.What, a.Method, a.Path, r.Status, r.Body)
			}
		}
		if after := w.Snapshot(t); after != before {
			t.Errorf("header-less operator requests changed the world: %s", SnapshotDiff(before, after))
		}
	})
}
