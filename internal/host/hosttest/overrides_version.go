//go:build integration

package hosttest

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
)

// wallClock is wall time plus an offset the test advances: a time-bound grant is
// minted against real time (the permission resolver reads the wall clock) and the
// test then moves the commands and the reads past its expiry without sleeping.
type WallClock struct{ offset atomic.Int64 }

func (c *WallClock) Now() time.Time { return time.Now().Add(time.Duration(c.offset.Load())) }

func (c *WallClock) Advance(d time.Duration) { c.offset.Add(int64(d)) }

// storedGrants is the member's STORED granted overrides (expired ones included),
// name to expiry, read through the repository.
func (f HTTPFixture) StoredGrants(t *testing.T, tenantID, membershipID string) map[string]time.Time {
	t.Helper()
	m, err := adapters.NewMembershipRepository(f.Pool, pg.NewTransactor(f.Pool)).GetByID(t.Context(), tenancy.ID(tenantID), memberid.ID(membershipID))
	if err != nil {
		t.Fatalf("read membership %s: %v", membershipID, err)
	}
	out := map[string]time.Time{}
	for _, g := range m.GrantedPermissions() {
		out[g.Permission.Name()] = g.ExpiresAt
	}
	return out
}
