package command_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// policyTenantUoW runs fn directly and records the tenant the handler asked for.
type policyTenantUoW struct{ tenants []string }

func (u *policyTenantUoW) WithinTenantTx(ctx context.Context, tenantID tenancy.ID, fn func(context.Context) error) error {
	u.tenants = append(u.tenants, tenantID.String())
	return fn(ctx)
}

// versionGuardStore is the replica's rule in memory: store only a newer version.
type versionGuardStore struct {
	byTenant map[tenancy.ID]commercepolicy.Versioned
	err      error
}

func (s *versionGuardStore) StoreIfNewer(_ context.Context, id tenancy.ID, p commercepolicy.Versioned) (bool, error) {
	if s.err != nil {
		return false, s.err
	}
	if cur, ok := s.byTenant[id]; ok && cur.Version >= p.Version {
		return false, nil
	}
	s.byTenant[id] = p
	return true, nil
}

// GOR-I4: Purchase's replica stores a newer version only, in the tenant's own transaction; a replay or
// a reordered event stores nothing.
func TestApplyPolicyHandler_StoresNewerAndIgnoresReplayAndReorder(t *testing.T) {
	t.Parallel()
	store := &versionGuardStore{byTenant: map[tenancy.ID]commercepolicy.Versioned{}}
	uow := &policyTenantUoW{}
	h := command.NewApplyPolicyHandler(uow, store)
	tid := tenancy.ID(uuid.NewString())
	loose := commercepolicy.Default()
	loose.Purchase.OverReceiptBps = 500

	apply := func(version int64, p commercepolicy.Policy) bool {
		t.Helper()
		out, err := h.Handle(t.Context(), command.ApplyPolicyCommand{TenantID: tid, Version: version, Policy: p})
		require.NoError(t, err)
		return out.Stored
	}
	require.True(t, apply(2, loose))
	require.False(t, apply(2, loose), "a replay stores nothing")
	require.False(t, apply(1, commercepolicy.Default()), "an older version never rolls the replica back")
	require.Equal(t, 500, store.byTenant[tid].Policy.Purchase.OverReceiptBps)
	require.True(t, apply(3, commercepolicy.Default()))
	require.Equal(t, []string{tid.String(), tid.String(), tid.String(), tid.String()}, uow.tenants)
}

func TestApplyPolicyHandler_RefusesWhatItWouldNotStore(t *testing.T) {
	t.Parallel()
	store := &versionGuardStore{byTenant: map[tenancy.ID]commercepolicy.Versioned{}}
	h := command.NewApplyPolicyHandler(&policyTenantUoW{}, store)
	tid := tenancy.ID(uuid.NewString())
	for name, cmd := range map[string]command.ApplyPolicyCommand{
		"no tenant":       {Version: 1, Policy: commercepolicy.Default()},
		"version zero":    {TenantID: tid, Version: 0, Policy: commercepolicy.Default()},
		"an empty policy": {TenantID: tid, Version: 1},
	} {
		_, err := h.Handle(t.Context(), cmd)
		require.Error(t, err, name)
	}
	require.Empty(t, store.byTenant)
	store.err = errors.New("db down")
	_, err := h.Handle(t.Context(), command.ApplyPolicyCommand{TenantID: tid, Version: 1, Policy: commercepolicy.Default()})
	require.Error(t, err, "a store failure surfaces so the event is retried")
}
