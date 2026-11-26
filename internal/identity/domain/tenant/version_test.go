package tenant_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// C5-1: a section edit that changes something moves the tenant's version by one; an edit that changes
// nothing leaves it, so a re-sent unchanged form never makes a colleague's copy stale.
func TestTenantVersion_MovesOnlyWithARealSectionChange(t *testing.T) {
	t.Parallel()
	tn := newPendingTenant(t)
	require.EqualValues(t, 0, tn.Version(), "never changed")

	require.NoError(t, tn.UpdateProfile("New Acme Pharma Pvt Ltd", "Acme New", testNow))
	require.EqualValues(t, 1, tn.Version())

	require.NoError(t, tn.UpdateProfile("New Acme Pharma Pvt Ltd", "Acme New", testNow))
	require.EqualValues(t, 1, tn.Version(), "the same names again change nothing")

	require.NoError(t, tn.UpdateProfile("Newer Acme Pharma Pvt Ltd", "Acme New", testNow))
	require.EqualValues(t, 2, tn.Version())
}
