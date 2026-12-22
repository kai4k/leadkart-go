//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Review G4 final M-6: the lead's assignment version (the fencing token the lead-assigned event
// carries) is persisted with the assignment and read back, so it keeps counting across loads.
func TestCrmLeadRepository_PersistsTheAssignmentVersion(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	ctx := t.Context()
	leads := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	tid := tenant.ID(ids.NewV7().String())
	tctx := withTenantCtxFromString(ctx, tid.String())
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)

	l, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(ids.NewV7().String()), tid, newSnapshot(t, ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := leads.Add(tctx, l); err != nil {
		t.Fatal(err)
	}
	by := uuid.NewString()
	for range 2 {
		if err := leads.UpdateByID(tctx, tid, l.ID(), func(x *crmlead.CrmLead) (bool, error) {
			return true, x.Assign(uuid.NewString(), by, "route", now)
		}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := leads.GetByID(tctx, tid, l.ID())
	if err != nil {
		t.Fatal(err)
	}
	if got.AssignmentVersion() != 2 {
		t.Fatalf("assignment version after two assignments = %d, want 2", got.AssignmentVersion())
	}
}
