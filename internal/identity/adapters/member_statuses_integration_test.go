//go:build integration

// arch-test:parallel-safe — a fresh tenant and fresh persons on the shared pgtest container.
// arch-test:no-timeout-needed — a handful of single-statement queries on t.Context().

package adapters_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// A member whose person is globally suspended, or switched off, cannot be told anything, though the membership in
// the company is Active.
func TestMemberStatuses_APersonWhoCannotSignInIsNotAnActiveMember(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	tenants := adapters.NewTenantRepository(pool, tx)
	persons := adapters.NewPersonRepository(pool, tx)
	members := adapters.NewMembershipRepository(pool, tx)
	tid := seedTenant(t, tenants).ID()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	handler := query.NewIsActiveMemberHandler(adapters.NewMemberStatuses(members, persons))

	member := func(snap person.Snapshot) membership.ID {
		base := newPerson(t, "ms-"+ids.NewV7().String()+"@example.test")
		snap.ID, snap.Email, snap.FirstName, snap.LastName, snap.CreatedAt = base.ID(), base.Email(), "Pat", "Member", testNow
		require.NoError(t, persons.Add(t.Context(), person.UnmarshalFromDB(snap)))
		m, err := membership.New(membership.ID(ids.NewV7().String()), snap.ID, tid, membership.ID(""), testNow)
		require.NoError(t, err)
		require.NoError(t, members.Add(ctx, m))
		return m.ID()
	}
	active := member(person.Snapshot{IsActive: true})
	suspended := member(person.Snapshot{IsActive: true, IsGloballySuspended: true, GlobalSuspensionReason: "fraud", GloballySuspendedAt: testNow})
	off := member(person.Snapshot{IsActive: false})

	for name, tc := range map[string]struct {
		id   membership.ID
		want bool
	}{"an active person": {active, true}, "a globally suspended person": {suspended, false}, "an inactive person": {off, false}} {
		got, err := handler.Handle(t.Context(), query.IsActiveMemberQuery{TenantID: tid, Member: tc.id})
		require.NoError(t, err, name)
		require.Equal(t, tc.want, got, name)
	}
}
