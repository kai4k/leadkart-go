package command_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// fakeTenantUoW runs fn directly; the tenant the handler asked for is recorded.
type fakeTenantUoW struct{ tenants []string }

func (u *fakeTenantUoW) WithinTenantTx(ctx context.Context, tenantID tenancy.ID, fn func(context.Context) error) error {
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

func TestApplyPolicyHandler_StoresInTheTenantsTransaction(t *testing.T) {
	t.Parallel()
	store := &versionGuardStore{byTenant: map[tenancy.ID]commercepolicy.Versioned{}}
	uow := &fakeTenantUoW{}
	tid := tenancy.ID(uuid.NewString())

	out, err := command.NewApplyPolicyHandler(uow, store).Handle(t.Context(), command.ApplyPolicyCommand{TenantID: tid, Version: 2, Policy: commercepolicy.Default()})

	require.NoError(t, err)
	require.True(t, out.Stored)
	require.Equal(t, int64(2), store.byTenant[tid].Version)
	require.Equal(t, []string{tid.String()}, uow.tenants)
}

func TestApplyPolicyHandler_RefusesWhatItWouldNotStore(t *testing.T) {
	t.Parallel()
	store := &versionGuardStore{byTenant: map[tenancy.ID]commercepolicy.Versioned{}}
	h := command.NewApplyPolicyHandler(&fakeTenantUoW{}, store)
	tid := tenancy.ID(uuid.NewString())

	bad := commercepolicy.Default()
	bad.Expiry.StopMonthsBefore = -1
	for name, cmd := range map[string]command.ApplyPolicyCommand{
		"no tenant":         {Version: 1, Policy: commercepolicy.Default()},
		"version zero":      {TenantID: tid, Version: 0, Policy: commercepolicy.Default()},
		"an invalid policy": {TenantID: tid, Version: 1, Policy: bad},
		"an empty policy":   {TenantID: tid, Version: 1},
	} {
		if _, err := h.Handle(t.Context(), cmd); err == nil {
			t.Errorf("%s must be refused (retry, then dead letter), never stored", name)
		}
	}
	if len(store.byTenant) != 0 {
		t.Fatal("nothing invalid may reach the replica")
	}
	store.err = errors.New("db down")
	if _, err := h.Handle(t.Context(), command.ApplyPolicyCommand{TenantID: tid, Version: 1, Policy: commercepolicy.Default()}); err == nil {
		t.Fatal("a store failure must surface so the event is retried")
	}
}
