//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).
//
// arch-test:raw-sql-justified — sets a member's status as the schema owner; the HTTP API reaches
// the left state only through the leaver flow, and this test reads the probe against each state in
// isolation.

package main

import (
	"log/slog"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric/noop"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ADR 0079: Tasks may be assigned to an inactive member (same rule as leads); only a member who
// has left is refused. The probe Tasks' create and reassign handlers use is the bridge over the
// reporting-tree reader, so it is exercised end to end against the three states. (The reader's own
// tests live with it: internal/identity/adapters/reporting_tree_pg_integration_test.go.)
func TestCreateWorkItem_InactiveAssigneeAccepted(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "taskstates")
	tid, err := tenant.ParseID(owner.TenantID)
	if err != nil {
		t.Fatalf("tenant id: %v", err)
	}
	tree := identityadapters.NewReportingTreePG(pg.NewTransactor(f.Pool), slog.New(slog.DiscardHandler), noop.NewMeterProvider().Meter("test"))
	members := bridges.TaskMembers{Directory: tree}
	active := f.createMember(t, owner, "act").membershipID
	inactive := f.createMember(t, owner, "ina").membershipID
	left := f.createMember(t, owner, "lef").membershipID
	for member, status := range map[string]string{inactive: "inactive", left: "left"} {
		ownerDo(t, f.Pool, func(conn *pgx.Conn) error {
			_, err := conn.Exec(t.Context(), `UPDATE identity.tenant_memberships SET status = $2 WHERE id = $1`, member, status)
			return err
		})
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
