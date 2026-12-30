package adapters_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
)

// A member whose person is globally suspended, or switched off, cannot be told anything and may work nothing,
// though the membership in the company is Active.
func TestMemberStatuses_APersonWhoCannotSignInIsNotAnActiveMember(t *testing.T) {
	t.Parallel()
	persons, members := persontest.NewFakeRepository(), membershiptest.NewFakeRepository()
	const tid = tenancy.ID("01923400-0000-7000-8000-00000000a000")
	at := time.Date(2026, 5, 24, 0, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		snap person.Snapshot
		want membership.Status
	}{
		"active":             {person.Snapshot{IsActive: true}, membership.StatusActive},
		"globally-suspended": {person.Snapshot{IsActive: true, IsGloballySuspended: true, GlobalSuspensionReason: "fraud", GloballySuspendedAt: at}, membership.StatusInactive},
		"switched-off":       {person.Snapshot{}, membership.StatusInactive},
	} {
		addr, err := email.New(name + "@example.test")
		if err != nil {
			t.Fatal(err)
		}
		tc.snap.ID, tc.snap.Email, tc.snap.FirstName, tc.snap.LastName, tc.snap.CreatedAt = person.ID("p-"+name), addr, "Pat", "Member", at
		if err := persons.Add(t.Context(), person.UnmarshalFromDB(tc.snap)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		m, err := membership.New(memberid.ID("m-"+name), tc.snap.ID, tid, memberid.ID(""), at)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := members.Add(t.Context(), m); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := adapters.NewMemberStatuses(members, persons).MemberStatus(t.Context(), tid, m.ID())
		if err != nil || got != tc.want {
			t.Errorf("%s: status %v (%v), want %v", name, got, err, tc.want)
		}
		resolver := permissions.NewResolver(members, roletest.NewFakeRepository(), time.Now)
		work, err := adapters.NewWorkMembers(members, persons, resolver).GetWorkMember(t.Context(), tid, m.ID())
		if err != nil || work.Active != (tc.want == membership.StatusActive) {
			t.Errorf("%s: may act %v (%v), want %v", name, work.Active, err, tc.want == membership.StatusActive)
		}
	}
}
