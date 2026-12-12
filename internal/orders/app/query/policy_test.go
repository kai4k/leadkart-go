package query_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

type failingPolicy struct{ err error }

func (f failingPolicy) ReadPolicy(context.Context, tenant.ID) (commercepolicy.Versioned, error) {
	return commercepolicy.Versioned{}, f.err
}

func TestGetPolicy_ReadsTheReplicaAndRequiresATenant(t *testing.T) {
	t.Parallel()
	h := query.NewGetPolicyHandler(initialPolicy{})

	got, err := h.Handle(t.Context(), query.GetPolicyQuery{TenantID: "t-1"})
	require.NoError(t, err)
	require.Equal(t, commercepolicy.Initial(), got)

	_, err = h.Handle(t.Context(), query.GetPolicyQuery{})
	require.Error(t, err)

	boom := errors.New("replica down")
	_, err = query.NewGetPolicyHandler(failingPolicy{err: boom}).Handle(t.Context(), query.GetPolicyQuery{TenantID: "t-1"})
	require.ErrorIs(t, err, boom)
}
