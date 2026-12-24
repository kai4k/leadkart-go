//go:build integration

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
)

// The stats count the staff queue only: pending requests whose approver is the platform.
func TestPlatformStats_CountsOnlyPendingStaffEmailChangeRequests(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	w := newECRWorld(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	stats := adapters.NewPlatformStatsReaderPG(pool, pg.NewTransactor(pool))
	before, err := stats.Base(ctx)
	require.NoError(t, err)

	tn := seedTenant(t, w.tenants)
	for _, approver := range []emailchange.Approver{emailchange.ApproverCompany, emailchange.ApproverPlatform, emailchange.ApproverPlatform} {
		p, m := w.member(t, tn.ID(), faketest.New(t).Email("stats"))
		w.file(t, tn.ID(), m, p, faketest.New(t).Email("stats-new"), approver, testNow)
	}
	p, m := w.member(t, tn.ID(), faketest.New(t).Email("stats-done"))
	done := w.file(t, tn.ID(), m, p, faketest.New(t).Email("stats-done-new"), emailchange.ApproverPlatform, testNow)
	require.NoError(t, w.requests.UpdateByID(ctx, tn.ID(), done.ID(), func(r *emailchange.Request) (bool, error) {
		return true, r.Cancel(emailchange.CancelSuperseded, m, testNow)
	}))

	after, err := stats.Base(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, after.EmailChangeRequestsPending-before.EmailChangeRequestsPending)
}

func TestPlatformStats_CountsCompaniesPeopleAndActiveMembers(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	w := newECRWorld(t)
	stats := adapters.NewPlatformStatsReaderPG(pool, pg.NewTransactor(pool))
	before, err := stats.Base(t.Context())
	require.NoError(t, err)

	tn := seedTenant(t, w.tenants)
	for range 2 {
		w.member(t, tn.ID(), faketest.New(t).Email("counted"))
	}

	after, err := stats.Base(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, after.TenantsTotal-before.TenantsTotal)
	require.Equal(t, 2, after.PersonsTotal-before.PersonsTotal)
	require.Equal(t, 2, after.MembershipsActive-before.MembershipsActive)
}
