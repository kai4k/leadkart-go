package membership_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

func importedInput(t *testing.T) membership.ImportedMember {
	t.Helper()
	return membership.ImportedMember{
		ID:        newMembershipID(t),
		PersonID:  newPersonID(t),
		TenantID:  newTenantID(t),
		CreatedBy: newMembershipID(t),
		ImportID:  ids.NewV7().String(),
		RoleIDs:   []role.ID{role.ID(ids.NewV7().String()), role.ID(ids.NewV7().String())},
		ReportsTo: newMembershipID(t),
	}
}

// An imported member starts Inactive (activation is the admin's next step), with the roles and the
// manager of their row and the import that created them, and record Registered (the drain batches
// a chunk's into one event).
func TestNewImported_StartsInactiveWithRolesManagerAndImport(t *testing.T) {
	t.Parallel()
	in := importedInput(t)
	m, err := membership.NewImported(in, testNow)
	if err != nil {
		t.Fatalf("NewImported: %v", err)
	}
	if m.Status() != membership.StatusInactive {
		t.Errorf("Status() = %v, want inactive", m.Status())
	}
	if got := m.RoleAssignments(); !slices.Equal(got, in.RoleIDs) {
		t.Errorf("RoleAssignments() = %v, want %v", got, in.RoleIDs)
	}
	if m.ReportsTo() != in.ReportsTo {
		t.Errorf("ReportsTo() = %v, want %v", m.ReportsTo(), in.ReportsTo)
	}
	if m.ImportID() != in.ImportID {
		t.Errorf("ImportID() = %q, want %q", m.ImportID(), in.ImportID)
	}
	if m.ID() != in.ID || m.PersonID() != in.PersonID || m.TenantID() != in.TenantID || m.CreatedBy() != in.CreatedBy {
		t.Error("ids differ from the input")
	}
	if !m.JoinedAt().Equal(testNow) || !m.LeftAt().IsZero() {
		t.Errorf("JoinedAt %v LeftAt %v, want now and zero", m.JoinedAt(), m.LeftAt())
	}
	if events := m.PullEvents(); len(events) != 1 {
		t.Errorf("events = %v, want only Registered", events)
	}

	// No manager and no role are fine (the top of a tree, a member with no role yet), and so is no
	// creator: platform staff importing inside the operator scope have no membership in the company
	// (authn.ActorMembershipID answers "" there), exactly as for POST /users.
	in2 := importedInput(t)
	in2.ReportsTo, in2.RoleIDs, in2.CreatedBy = "", nil, ""
	m2, err := membership.NewImported(in2, testNow)
	if err != nil {
		t.Fatalf("NewImported without manager and roles: %v", err)
	}
	if !m2.ReportsTo().IsZero() || len(m2.RoleAssignments()) != 0 {
		t.Errorf("ReportsTo %q roles %v, want none", m2.ReportsTo(), m2.RoleAssignments())
	}

	// The import id is stored canonical (the lowercase hyphenated form).
	in3 := importedInput(t)
	upper := "0190A000-0000-7000-8000-0000000000AB"
	in3.ImportID = upper
	m3, err := membership.NewImported(in3, testNow)
	if err != nil {
		t.Fatalf("NewImported upper-case import id: %v", err)
	}
	if m3.ImportID() != "0190a000-0000-7000-8000-0000000000ab" {
		t.Errorf("ImportID() = %q, want the canonical form", m3.ImportID())
	}
}

func TestNewImported_Invariants(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*membership.ImportedMember){
		"duplicate role":    func(in *membership.ImportedMember) { in.RoleIDs = []role.ID{in.RoleIDs[0], in.RoleIDs[0]} },
		"self manager":      func(in *membership.ImportedMember) { in.ReportsTo = in.ID },
		"bad import id":     func(in *membership.ImportedMember) { in.ImportID = "not-a-uuid" },
		"empty import id":   func(in *membership.ImportedMember) { in.ImportID = "" },
		"no id":             func(in *membership.ImportedMember) { in.ID = "" },
		"no person":         func(in *membership.ImportedMember) { in.PersonID = "" },
		"no tenant":         func(in *membership.ImportedMember) { in.TenantID = "" },
		"role not a uuid":   func(in *membership.ImportedMember) { in.RoleIDs = []role.ID{"nope"} },
		"manager not uuid":  func(in *membership.ImportedMember) { in.ReportsTo = "nope" },
		"creator is itself": func(in *membership.ImportedMember) { in.CreatedBy = in.ID },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := importedInput(t)
			mutate(&in)
			if _, err := membership.NewImported(in, testNow); !errors.Is(err, membership.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
}

// The import filter narrows the listing like every other filter.
func TestListFilter_ImportIDIsANarrowing(t *testing.T) {
	t.Parallel()
	if !(membership.ListFilter{ImportID: ids.NewV7().String()}).Narrowed() {
		t.Error("Narrowed() = false with an import id")
	}
	if (membership.ListFilter{Status: membership.FilterAll}).Narrowed() {
		t.Error("Narrowed() = true with no filter beyond the status")
	}
}
