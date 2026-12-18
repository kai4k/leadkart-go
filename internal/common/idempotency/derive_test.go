package idempotency_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/idempotency"
)

func TestDerivedID_SameCallSameRecordSameID(t *testing.T) {
	t.Parallel()
	a := idempotency.DerivedID("bulk-reminder", "lead-1", "cmd-1")
	if _, err := uuid.Parse(a); err != nil {
		t.Fatalf("not a UUID: %q", a)
	}
	if b := idempotency.DerivedID("bulk-reminder", "lead-1", "cmd-1"); a != b {
		t.Fatalf("same inputs gave %s and %s", a, b)
	}
	for name, other := range map[string]string{
		"another lead":    idempotency.DerivedID("bulk-reminder", "lead-2", "cmd-1"),
		"another command": idempotency.DerivedID("bulk-reminder", "lead-1", "cmd-2"),
		"another purpose": idempotency.DerivedID("other", "lead-1", "cmd-1"),
		"parts run on":    idempotency.DerivedID("bulk-reminder", "lead-1cmd", "-1"),
	} {
		if other == a {
			t.Fatalf("%s gave the same id", name)
		}
	}
}
