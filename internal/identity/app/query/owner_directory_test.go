package query_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ownerMembers is a company of members (any status) with their person's email.
type ownerMembers struct {
	byID map[membership.ID]membership.MemberByEmail
}

func (o ownerMembers) ListCurrentByMobiles(_ context.Context, _ tenant.ID, mobiles []string) (map[string]membership.ID, error) {
	out := map[string]membership.ID{}
	for id, m := range o.byID {
		for _, mobile := range mobiles {
			if m.Membership.Mobile() == mobile && m.Membership.Status() != membership.StatusLeft {
				out[mobile] = id
			}
		}
	}
	return out, nil
}

func (o ownerMembers) ListByEmails(_ context.Context, _ tenant.ID, es []email.Address) ([]membership.MemberByEmail, error) {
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

func (o ownerMembers) GetByIDs(_ context.Context, _ tenant.ID, ids []membership.ID) ([]*membership.Membership, error) {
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
	members, persons := ownerMembers{byID: map[membership.ID]membership.MemberByEmail{}}, ownerPersons{}
	add := func(mobile, addr string, status membership.Status) membership.ID {
		id, pid := membership.ID(ids.NewV7().String()), person.ID(ids.NewV7().String())
		a, err := email.New(addr)
		require.NoError(t, err)
		members.byID[id] = membership.MemberByEmail{Email: a, Membership: membership.UnmarshalFromDB(membership.Snapshot{
			ID: id, PersonID: pid, TenantID: testTenantID, Status: status, Mobile: mobile, JoinedAt: testNow})}
		persons[pid] = a
		return id
	}
	rep := add("+919829012345", "rep@owner.test", membership.StatusActive)
	off := add("", "off@owner.test", membership.StatusInactive)
	left := add("+919829054321", "left@owner.test", membership.StatusLeft)

	byKeys := query.NewCurrentMembersByOwnerKeysHandler(members)
	got, err := byKeys.Handle(t.Context(), query.CurrentMembersByOwnerKeysQuery{TenantID: testTenantID,
		Mobiles: []string{"+919829012345", "+919829054321", "junk"}, Emails: []string{"OFF@owner.test", "left@owner.test", "nobody@owner.test"}})
	require.NoError(t, err)
	require.Equal(t, map[string]membership.ID{"+919829012345": rep}, got.ByMobile)
	require.Equal(t, map[string]membership.ID{"off@owner.test": off}, got.ByEmail, "keyed by the stored (lower-case) address")

	keysOf := query.NewOwnerKeysOfMembersHandler(members, persons)
	held, err := keysOf.Handle(t.Context(), query.OwnerKeysOfMembersQuery{TenantID: testTenantID, Members: []membership.ID{rep, off, left}})
	require.NoError(t, err)
	require.Equal(t, map[membership.ID]query.OwnerKeys{
		rep: {Mobile: "+919829012345", Email: "rep@owner.test"},
		off: {Email: "off@owner.test"},
	}, held, "a leaver holds no key")

	_, err = byKeys.Handle(t.Context(), query.CurrentMembersByOwnerKeysQuery{Mobiles: []string{"+919829012345"}})
	require.Error(t, err, "a tenant is required")
}
