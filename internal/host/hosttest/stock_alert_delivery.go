//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"
)

// inbox returns the caller own notifications.
func Inbox(t *testing.T, f HTTPFixture, tok string) []struct{ Category, Title, Body, DeepLink string } {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/notifications?page_size=100", tok, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("inbox: %d %s", r.Status, r.Body)
	}
	var page struct {
		Items []struct {
			Category string `json:"category"`
			Title    string `json:"title"`
			Body     string `json:"body"`
			DeepLink string `json:"deep_link"`
		} `json:"items"`
	}
	if err := json.Unmarshal(r.Body, &page); err != nil {
		t.Fatal(err)
	}
	out := make([]struct{ Category, Title, Body, DeepLink string }, 0, len(page.Items))
	for _, it := range page.Items {
		out = append(out, struct{ Category, Title, Body, DeepLink string }{it.Category, it.Title, it.Body, it.DeepLink})
	}
	return out
}
