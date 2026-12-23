//go:build integration

package hosttest

import (
	"testing"
)

func NoticesOf(t *testing.T, f HTTPFixture, tok, category string) []struct{ Category, Title, Body, DeepLink string } {
	t.Helper()
	var out []struct{ Category, Title, Body, DeepLink string }
	for _, it := range Inbox(t, f, tok) {
		if it.Category == category {
			out = append(out, it)
		}
	}
	return out
}
