package main

import (
	"os"
	"strings"
	"testing"
)

// An unregistered or unscheduled purge fails silently: the tables just grow.
func TestWiring_TheRetentionPurgeIsRegisteredAndScheduled(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("wire_identity.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"jobs.NewRetentionPurgeWorker(", "jobs.RetentionPurgePeriodicJob()", "messaging.PurgeInbox(", "Families.PurgeDeadTokens"} {
		if !strings.Contains(string(src), want) {
			t.Errorf("wire_identity.go does not call %s", want)
		}
	}
}
