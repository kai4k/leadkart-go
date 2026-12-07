package membership_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Owner decision 2026-12-08 (C1(a), review M9): a membership elsewhere that is still current (Active
// or Inactive, never Left) makes the person's shared login that company's too. One predicate for
// every reader, in and out of a transaction.
func TestCurrentElsewhere(t *testing.T) {
	t.Parallel()
	const here, there = tenant.ID("t-here"), tenant.ID("t-there")
	ref := func(tid tenant.ID, s membership.Status) membership.Ref {
		return membership.Ref{ID: membership.ID(string(tid) + s.String()), TenantID: tid, Status: s}
	}
	cases := []struct {
		name string
		refs []membership.Ref
		want bool
	}{
		{"none", nil, false},
		{"only here, any status", []membership.Ref{ref(here, membership.StatusActive), ref(here, membership.StatusInactive)}, false},
		{"active elsewhere", []membership.Ref{ref(there, membership.StatusActive)}, true},
		{"switched off elsewhere", []membership.Ref{ref(there, membership.StatusInactive)}, true},
		{"left elsewhere", []membership.Ref{ref(there, membership.StatusLeft)}, false},
		{"left here, inactive elsewhere", []membership.Ref{ref(here, membership.StatusLeft), ref(there, membership.StatusInactive)}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := membership.CurrentElsewhere(tc.refs, here); got != tc.want {
				t.Fatalf("CurrentElsewhere = %v, want %v", got, tc.want)
			}
		})
	}
}

// The departure's one Active-only reader (whether a temporary password stays usable elsewhere)
// shares the shape: only an Active membership elsewhere signs in.
func TestActiveElsewhere(t *testing.T) {
	t.Parallel()
	const here, there = tenant.ID("t-here"), tenant.ID("t-there")
	refs := []membership.Ref{{ID: "a", TenantID: there, Status: membership.StatusInactive}, {ID: "b", TenantID: here, Status: membership.StatusActive}}
	if membership.ActiveElsewhere(refs, here) {
		t.Fatal("switched off elsewhere counted as Active elsewhere")
	}
	refs = append(refs, membership.Ref{ID: "c", TenantID: there, Status: membership.StatusActive})
	if !membership.ActiveElsewhere(refs, here) {
		t.Fatal("Active elsewhere not counted")
	}
}

// RefOf is the membership's ref, so a reader holding aggregates asks the same predicate.
func TestRefOf(t *testing.T) {
	t.Parallel()
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: "m1", PersonID: "p1", TenantID: "t1", Status: membership.StatusInactive})
	if got := membership.RefOf(m); got != (membership.Ref{ID: "m1", TenantID: "t1", Status: membership.StatusInactive}) {
		t.Fatalf("RefOf = %+v", got)
	}
}
