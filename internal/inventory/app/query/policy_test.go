package query_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

func TestGetPolicy_AnswersTheReplicaAndRefusesNoTenant(t *testing.T) {
	t.Parallel()
	pol := policytest.Default()
	h := query.NewGetPolicyHandler(pol)
	got, err := h.Handle(t.Context(), query.GetPolicyQuery{TenantID: "t1"})
	require.NoError(t, err)
	require.Equal(t, pol.Value, got)
	_, err = h.Handle(t.Context(), query.GetPolicyQuery{})
	require.Error(t, err)
}
