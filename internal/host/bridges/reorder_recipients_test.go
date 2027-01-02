package bridges_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
)

type fakeManager memberid.ID

func (f fakeManager) EffectiveManager(context.Context, tenancy.ID, string) (string, error) {
	return string(f), nil
}

type fakeDistributors []memberid.ID

func (f fakeDistributors) LeadAssigners(context.Context, tenancy.ID) ([]memberid.ID, error) {
	return f, nil
}

func TestReorderRecipients(t *testing.T) {
	t.Parallel()
	owner, mgr, standIn, dist := memberid.ID(uuid.NewString()), memberid.ID(uuid.NewString()), memberid.ID(uuid.NewString()), memberid.ID(uuid.NewString())
	tid := tenancy.ID(uuid.NewString())
	resolve := func(owned bool, manager memberid.ID, standIn memberid.ID) []memberid.ID {
		r := bridges.ReorderRecipients{Owners: fakeOwner{owner, owned}, Managers: fakeManager(manager), Distributors: fakeDistributors{dist}}
		got, err := r.ReorderRecipients(t.Context(), tid, "lead", owner, standIn)
		require.NoError(t, err)
		return got
	}

	require.Equal(t, []memberid.ID{owner, mgr}, resolve(true, mgr, ""), "the assignee and their team lead")
	require.Equal(t, []memberid.ID{owner}, resolve(true, "", ""), "nobody above the assignee")
	require.Equal(t, []memberid.ID{standIn}, resolve(true, mgr, standIn), "the stand-in alone while the assignee has left")
	require.Equal(t, []memberid.ID{dist}, resolve(false, mgr, ""), "a customer nobody owns goes to the distributors")
}
