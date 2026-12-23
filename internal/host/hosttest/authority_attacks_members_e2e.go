//go:build integration

package hosttest

import (
	"testing"
)

// targetRank is the rank a target was built with.
func (w *AttackWorld) TargetRank(key string) int {
	if key == "gone" {
		return 50
	}
	return w.Rank(key)
}

func (w *AttackWorld) TargetID(t *testing.T, key string) string {
	t.Helper()
	if key == "gone" {
		return w.Gone.MembershipID
	}
	return w.Mid(t, key)
}
