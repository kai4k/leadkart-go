package command_test

import (
	"context"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// fixedNow is the deterministic instant test fixtures pass to
// handlers per the clock-injection refactor.
var fixedNow = time.Date(2026, 5, 26, 10, 0, 0, 0, time.UTC)

// mayAssign is the actor's scope as a reassignment target rule (the resolved scope's MayAssignTo):
// the target must be one of ids.
func mayAssign(ids ...string) func(string) bool {
	return func(member string) bool { return slices.Contains(ids, member) }
}

// fakeMemberships is the in-test MembershipReader. Active is the set
// of memberships that pass the existence probe.
type fakeMemberships struct {
	Active   map[string]struct{}
	Managers map[string]string
}

func (f *fakeMemberships) ExistsCurrentInTenant(_ context.Context, _ tenancy.ID, membershipID string) (bool, error) {
	_, ok := f.Active[membershipID]
	return ok, nil
}

func (f *fakeMemberships) ManagerOf(_ context.Context, _ tenancy.ID, membershipID string) (string, error) {
	return f.Managers[membershipID], nil
}

func newFakeMemberships(ids ...string) *fakeMemberships {
	m := &fakeMemberships{Active: map[string]struct{}{}}
	for _, id := range ids {
		m.Active[id] = struct{}{}
	}
	return m
}
