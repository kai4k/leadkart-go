package query_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// ownerMembers is a company of members (any status) with their person's email.
type ownerMembers struct {
	byID map[memberid.ID]membership.MemberByEmail
}

func (o ownerMembers) ListCurrentByMobiles(_ context.Context, _ tenancy.ID, mobiles []string) (map[string]membership.MobileHolder, error) {
	out := map[string]membership.MobileHolder{}
	for id, m := range o.byID {
		for _, mobile := range mobiles {
			if m.Membership.Mobile() == mobile && m.Membership.Status() != membership.StatusLeft {
				out[mobile] = membership.MobileHolder{ID: id, SetByAdmin: m.Membership.MobileSetByAdmin()}
			}
		}
	}
	return out, nil
}

func (o ownerMembers) ListByEmails(_ context.Context, _ tenancy.ID, es []email.Address) ([]membership.MemberByEmail, error) {
	var out []membership.MemberByEmail
	for _, m := range o.byID {
		for _, e := range es {
			if m.Email.Equal(e) {
				out = append(out, m)
			}
		}
	}
	return out, nil
}

func (o ownerMembers) GetByIDs(_ context.Context, _ tenancy.ID, ids []memberid.ID) ([]*membership.Membership, error) {
	var out []*membership.Membership
	for _, id := range ids {
		if m, ok := o.byID[id]; ok {
			out = append(out, m.Membership)
		}
	}
	return out, nil
}

type ownerPersons map[person.ID]email.Address

func (o ownerPersons) GetByIDs(_ context.Context, ids []person.ID) (map[person.ID]*person.Person, error) {
	out := map[person.ID]*person.Person{}
	for _, id := range ids {
		if a, ok := o[id]; ok {
			p, err := person.New(id, a, "A", "B", testNow)
			if err != nil {
				return nil, err
			}
			out[id] = p
		}
	}
	return out, nil
}

// Lane OW: CRM's owner directory answers the company's CURRENT members by owner key (mobile or sign-in
// email; a leaver matches neither), and the keys members hold.
func TestOwnerDirectory(t *testing.T) {
	t.Parallel()
	members, persons := ownerMembers{byID: map[memberid.ID]membership.MemberByEmail{}}, ownerPersons{}
	add := func(mobile string, byAdmin bool, addr string, status membership.Status) memberid.ID {
		id, pid := memberid.ID(ids.NewV7().String()), person.ID(ids.NewV7().String())
		a, err := email.New(addr)
		require.NoError(t, err)
		members.byID[id] = membership.MemberByEmail{Email: a, Membership: membership.UnmarshalFromDB(membership.Snapshot{
			ID: id, PersonID: pid, TenantID: testTenantID, Status: status, Mobile: mobile, MobileSetByAdmin: byAdmin, JoinedAt: testNow})}
		persons[pid] = a
		return id
	}
	rep := add("+919829012345", true, "rep@owner.test", membership.StatusActive)
	off := add("", false, "off@owner.test", membership.StatusInactive)
	left := add("+919829054321", true, "left@owner.test", membership.StatusLeft)
	// A number the member set themself names them the owner of nothing (lane OW round 1, review I-2).
	self := add("+919829011111", false, "self@owner.test", membership.StatusActive)

	byKeys := query.NewCurrentMembersByOwnerKeysHandler(members)
	got, err := byKeys.Handle(t.Context(), query.CurrentMembersByOwnerKeysQuery{TenantID: testTenantID,
		Mobiles: []string{"+919829012345", "+919829054321", "+919829011111", "junk"}, Emails: []string{"OFF@owner.test", "left@owner.test", faketest.New(t).Email("nobody")}})
	require.NoError(t, err)
	require.Equal(t, map[string]memberid.ID{"+919829012345": rep}, got.ByMobile)
	require.Equal(t, map[string]memberid.ID{"off@owner.test": off}, got.ByEmail, "keyed by the stored (lower-case) address")

	keysOf := query.NewOwnerKeysOfMembersHandler(members, persons)
	held, err := keysOf.Handle(t.Context(), query.OwnerKeysOfMembersQuery{TenantID: testTenantID, Members: []memberid.ID{rep, off, left, self}})
	require.NoError(t, err)
	require.Equal(t, map[memberid.ID]query.OwnerKeys{
		rep:  {Mobile: "+919829012345", Email: "rep@owner.test"},
		off:  {Email: "off@owner.test"},
		self: {Email: "self@owner.test"},
	}, held, "a leaver holds no key; a self-set number is no key")

	_, err = byKeys.Handle(t.Context(), query.CurrentMembersByOwnerKeysQuery{Mobiles: []string{"+919829012345"}})
	require.Error(t, err, "a tenant is required")
}

// personMembers is a person's memberships across companies, any status.
type personMembers []*membership.Membership

func (p personMembers) ListAllForPerson(_ context.Context, id person.ID) ([]*membership.Membership, error) {
	var out []*membership.Membership
	for _, m := range p {
		if m.PersonID() == id {
			out = append(out, m)
		}
	}
	return out, nil
}

// Lane OW round 1: a staff email change re-addresses the person in every company; CRM asks the companies the
// person is a current member of (a leaver's company is none), by membership.
func TestCurrentMembershipsOfPerson(t *testing.T) {
	t.Parallel()
	pid := person.ID(ids.NewV7().String())
	tA, tB, tC := tenancy.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String())
	of := func(tid tenancy.ID, who person.ID, status membership.Status) *membership.Membership {
		return membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(ids.NewV7().String()), PersonID: who, TenantID: tid, Status: status, JoinedAt: testNow})
	}
	a, b := of(tA, pid, membership.StatusActive), of(tB, pid, membership.StatusInactive)
	h := query.NewCurrentMembershipsOfPersonHandler(personMembers{a, b, of(tC, pid, membership.StatusLeft), of(tA, person.ID(ids.NewV7().String()), membership.StatusActive)})
	got, err := h.Handle(t.Context(), query.CurrentMembershipsOfPersonQuery{PersonID: pid})
	require.NoError(t, err)
	require.Equal(t, map[tenancy.ID][]memberid.ID{tA: {a.ID()}, tB: {b.ID()}}, got)

	_, err = h.Handle(t.Context(), query.CurrentMembershipsOfPersonQuery{})
	require.Error(t, err, "a person is required")
}
