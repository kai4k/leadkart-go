//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

package ports_test

import (
	"log/slog"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric/noop"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

// ADR 0079: Tasks may be assigned to an inactive member (same rule as leads); only a member who
// has left is refused. The probe Tasks' create and reassign handlers use is the bridge over the
// reporting-tree reader, so it is exercised end to end against the three states. (The reader's own
// tests live with it: internal/identity/adapters/reporting_tree_pg_integration_test.go.)
func TestCreateWorkItem_InactiveAssigneeAccepted(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "taskstates")
	tid, err := tenant.ParseID(owner.TenantID)
	if err != nil {
		t.Fatalf("tenant id: %v", err)
	}
	tree := identityadapters.NewReportingTreePG(pg.NewTransactor(f.Pool), slog.New(slog.DiscardHandler), noop.NewMeterProvider().Meter("test"))
	members := bridges.NewTaskMembers(tree)
	active := f.CreateMember(t, owner, "act").MembershipID
	inactive := f.CreateMember(t, owner, "ina").MembershipID
	left := f.CreateMember(t, owner, "lef").MembershipID
	for member, status := range map[string]string{inactive: "inactive", left: "left"} {
		identitytest.SetMembershipStatus(t.Context(), t, f.Pool, member, status)
	}
	for name, tc := range map[string]struct {
		member string
		want   bool
	}{"active": {active, true}, "inactive": {inactive, true}, "left": {left, false}} {
		got, err := members.ExistsCurrentInTenant(t.Context(), tid, tc.member)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != tc.want {
			t.Errorf("%s assignee accepted = %v, want %v", name, got, tc.want)
		}
	}
}
