//go:build integration

package hosttest

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

type InboxLogLine struct {
	CreatedCount int    `json:"created_count"`
	FailedCount  int    `json:"failed_count"`
	Status       string `json:"status"`
}

// waitForLine waits until the import's log line reads want.
func WaitForLine(t *testing.T, f HTTPFixture, token string, importID uuid.UUID, what string, want InboxLogLine) {
	t.Helper()
	var line InboxLogLine
	WaitFor(t, what, func() bool {
		r := f.Do(t, http.MethodGet, "/api/v1/imports/"+importID.String(), token, nil)
		if r.Status != http.StatusOK {
			return false
		}
		line = DecodeInto[InboxLogLine](t, r.Body)
		return line == want
	})
}
