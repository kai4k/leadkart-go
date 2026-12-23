//go:build integration

package hosttest

import (
	"encoding/json"
	"testing"

	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
)

func (f HTTPFixture) NoteStatus(t *testing.T, body []byte) string {
	t.Helper()
	var n dispatchports.ConsignmentNoteDto
	if err := json.Unmarshal(body, &n); err != nil {
		t.Fatalf("decode note: %v %s", err, body)
	}
	return n.Status
}
