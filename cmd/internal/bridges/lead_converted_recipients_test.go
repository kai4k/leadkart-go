package bridges_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type fakeOwner struct {
	owner membership.ID
	ok    bool
}

func (f fakeOwner) OwnerOf(context.Context, tenant.ID, string) (membership.ID, bool, error) {
	return f.owner, f.ok, nil
}

type fakeAbove []hierarchy.Node

func (f fakeAbove) Ancestors(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	return f, nil
}

type fakeActive map[membership.ID]bool

func (f fakeActive) IsActive(_ context.Context, _ tenant.ID, m membership.ID) (bool, error) {
	return f[m], nil
}

func TestLeadConvertedRecipients_OwnerAndDirectManagerNotTheConverter(t *testing.T) {
	t.Parallel()
	owner, mgr, boss, conv := membership.ID(uuid.NewString()), membership.ID(uuid.NewString()), membership.ID(uuid.NewString()), membership.ID(uuid.NewString())
	tid := tenant.ID(uuid.NewString())
	above := fakeAbove{{ID: string(mgr), Depth: 1}, {ID: string(boss), Depth: 2}}
	resolve := func(o membership.ID, a fakeAbove, active fakeActive, by membership.ID) []membership.ID {
		r := bridges.LeadConvertedRecipients{Owners: fakeOwner{o, true}, Managers: a, Active: active}
		got, err := r.LeadConvertedRecipients(t.Context(), tid, "lead", by)
		require.NoError(t, err)
		return got
	}
	all := fakeActive{owner: true, mgr: true, boss: true, conv: true}

	require.Equal(t, []membership.ID{owner, mgr}, resolve(owner, above, all, conv), "owner and the direct manager only")
	require.Equal(t, []membership.ID{mgr}, resolve(owner, above, all, owner), "the converter is never told")
	require.Equal(t, []membership.ID{owner}, resolve(owner, above, fakeActive{owner: true}, conv), "an inactive manager gets none")
	require.Empty(t, resolve(owner, fakeAbove{{ID: string(mgr), Left: true}}, fakeActive{mgr: true}, conv), "a manager who left gets none; the next one up is not told in their stead")
	require.Empty(t, resolve(owner, nil, fakeActive{}, conv), "an owner not Active gets none")
}
