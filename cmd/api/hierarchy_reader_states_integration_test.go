//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// arch-test:raw-sql-justified — sets a member's status and reports_to as the schema owner; the
// HTTP API reaches the left state only through the leaver flow, and these tests read the reader
// against each state in isolation.

// The reporting-tree reader against the three membership states (ADR 0079): active, inactive
// (switched off, still with the company) and left. They live beside the other reader tests
// because the reader's fixture (a real database with members) is built here.

package main

import (
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// setStatus puts a member in one of the three states, as the schema owner.
func (w hierarchyWorld) setStatus(t *testing.T, member, status string) {
	t.Helper()
	w.mustOwnerExec(t, `UPDATE identity.tenant_memberships SET status = $2 WHERE id = $1`, member, status)
}

func TestReader_IsCurrentMember(t *testing.T) {
	w := newHierarchyWorld(t)
	tid := tenancy.ID(w.owner.TenantID)
	active, inactive, left := w.member(t, "act"), w.member(t, "ina"), w.member(t, "lef")
	w.setStatus(t, inactive, "inactive")
	w.setStatus(t, left, "left")
	other := w.f.registerAndLogin(t, "hierstates")
	for name, tc := range map[string]struct {
		tenant tenancy.ID
		member string
		want   bool
	}{
		"active":                  {tid, active, true},
		"inactive stays current":  {tid, inactive, true},
		"left":                    {tid, left, false},
		"unknown id":              {tid, "0190a000-0000-7000-8000-0000000000dd", false},
		"a member of another one": {tenancy.ID(other.TenantID), active, false},
	} {
		got, err := w.reader.IsCurrentMember(t.Context(), tc.tenant, tc.member)
		if err != nil {
			t.Fatalf("%s: IsCurrentMember: %v", name, err)
		}
		if got != tc.want {
			t.Errorf("%s: IsCurrentMember = %v, want %v", name, got, tc.want)
		}
	}
}

func TestReader_LeftMemberIDs(t *testing.T) {
	w := newHierarchyWorld(t)
	tid := tenancy.ID(w.owner.TenantID)
	_, inactive, left := w.member(t, "act"), w.member(t, "ina"), w.member(t, "lef")
	w.setStatus(t, inactive, "inactive")
	w.setStatus(t, left, "left")
	got, err := w.reader.LeftMemberIDs(t.Context(), tid)
	if err != nil {
		t.Fatalf("LeftMemberIDs: %v", err)
	}
	if !slices.Equal(got, []string{left}) {
		t.Errorf("LeftMemberIDs = %v, want only the member who left (%s)", got, left)
	}
}

func TestReader_SubtreeMarksLeft(t *testing.T) {
	w := newHierarchyWorld(t)
	tid := w.owner.TenantID
	active, inactive, left := w.member(t, "act"), w.member(t, "ina"), w.member(t, "lef")
	for _, m := range []string{active, inactive, left} {
		w.reportsTo(t, m, w.owner.MembershipID)
	}
	w.setStatus(t, inactive, "inactive")
	w.setStatus(t, left, "left")
	got := byID(w.subtree(t, tid, w.owner.MembershipID))
	for id, wantLeft := range map[string]bool{w.owner.MembershipID: false, active: false, inactive: false, left: true} {
		n, ok := got[id]
		if !ok {
			t.Errorf("member %s missing from the subtree", id)
			continue
		}
		if n.Left != wantLeft {
			t.Errorf("member %s: Left = %v, want %v", id, n.Left, wantLeft)
		}
	}
	up, err := w.reader.Ancestors(t.Context(), tenancy.ID(tid), active)
	if err != nil || len(up) != 1 || up[0].Left {
		t.Errorf("Ancestors(active) = %+v, %v; want the owner, not left", up, err)
	}
}

// Pins the existing rule: an inactive manager is passed over for the next active one above.
func TestReader_EffectiveManagerSkipsInactive(t *testing.T) {
	w := newHierarchyWorld(t)
	tid := tenancy.ID(w.owner.TenantID)
	a, b, c := w.member(t, "a"), w.member(t, "b"), w.member(t, "c")
	w.reportsTo(t, a, w.owner.MembershipID)
	w.reportsTo(t, b, a)
	w.reportsTo(t, c, b)
	w.setStatus(t, b, "inactive")
	got, err := w.reader.EffectiveManager(t.Context(), tid, c)
	if err != nil {
		t.Fatalf("EffectiveManager: %v", err)
	}
	if got != a {
		t.Errorf("effective manager of c = %s, want a (%s): the inactive parent is skipped", got, a)
	}
}
