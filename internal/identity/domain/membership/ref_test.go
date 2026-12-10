package membership_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// RefOf is the membership's ref, so a reader holding aggregates asks the same predicate.
func TestRefOf(t *testing.T) {
	t.Parallel()
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: "m1", PersonID: "p1", TenantID: "t1", Status: membership.StatusInactive})
	if got := membership.RefOf(m); got != (membership.Ref{ID: "m1", TenantID: "t1", Status: membership.StatusInactive}) {
		t.Fatalf("RefOf = %+v", got)
	}
}
