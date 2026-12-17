package main

import (
	"strings"
	"testing"
)

// Round 3, N-1: `go run ./cmd/worker replay-dead-letter -handler <name> -message-id <id>` is on-call's one way to
// deliver a replay-safe handler's dead letter again.
func TestParseReplayArgs(t *testing.T) {
	t.Parallel()
	h, id, err := parseReplayArgs([]string{"-handler", "crm.subscribers.IngestLeadPurchased", "-message-id", "0190a000-0000-7000-8000-0000000000e1"})
	if err != nil || h != "crm.subscribers.IngestLeadPurchased" || id != "0190a000-0000-7000-8000-0000000000e1" {
		t.Fatalf("parsed %q %q, %v", h, id, err)
	}
	for name, args := range map[string][]string{
		"none":       {},
		"no message": {"-handler", "x"},
		"no handler": {"-message-id", "y"},
		"extra":      {"-handler", "x", "-message-id", "y", "z"},
		"unknown":    {"-handler", "x", "-message-id", "y", "-all"},
	} {
		if _, _, err := parseReplayArgs(args); err == nil {
			t.Errorf("%s: no error, want a usage refusal", name)
		}
	}
	if _, _, err := parseReplayArgs(nil); err == nil || !strings.Contains(err.Error(), "replay-dead-letter") {
		t.Errorf("the usage must name the command: %v", err)
	}
}
