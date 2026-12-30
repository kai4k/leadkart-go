//go:build integration

package hosttest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	stddb "github.com/leadkart/leadkart-go/internal/common/testsupport/stddb"
)

// perfRequesters file three pending permission requests each: 2,100 wait, far more than a Home that
// walked the queue could afford (review FG-I1).
const perfRequesters = 700

// seedPerfApprovals files the pending requests and gathers statistics as the owner (as autovacuum
// does), so the planner sees a real queue.
func SeedPerfApprovals(t *testing.T, f HTTPFixture, tenantID string) {
	t.Helper()
	OwnerExec(t, f.Pool, func(ctx context.Context, q *stddb.Queries) error {
		require.NoError(t, q.ReplicaRole(ctx))
		require.NoError(t, q.SeedPerfApprovalPersons(ctx, perfRequesters))
		require.NoError(t, q.SeedPerfApprovalMemberships(ctx, stddb.SeedPerfApprovalMembershipsParams{TenantID: tenantID, Requesters: perfRequesters}))
		require.NoError(t, q.SeedPerfApprovalRequests(ctx, stddb.SeedPerfApprovalRequestsParams{TenantID: tenantID, Requesters: perfRequesters}))
		return q.AnalyzeDatabase(ctx)
	})
}
