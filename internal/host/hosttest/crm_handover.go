//go:build integration

package hosttest

import (
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// seedCrmLead seeds a lead with an optional assignee ("" = the unassigned pool) in a stage.
// It goes through the shipped CRM queries rather than hand-written SQL: the create path
// for a live lead, and, for "converted", the row-locked read-modify-write the convert
// command itself performs — conversion is a state change, and the create path has no
// converted_at. Both are states the CRM routes refuse to write and the handover queue
// only ever reads.
func (f HTTPFixture) SeedCrmLead(t *testing.T, tenantID, assignee, stage string) string {
	t.Helper()
	id := ids.NewV7().String()
	converted := stage == crmlead.StageConverted.String()
	lead := crmtest.Lead{
		ID:       id,
		TenantID: tenantID,
		Name:     "Handover Lead",
		Phone:    UniquePhone(),
		Assignee: assignee,
		Stage:    stage,
	}
	if converted {
		lead.Stage = "" // the convert step below lands it in converted
	}
	crmtest.SeedLeads(t.Context(), t, f.Pool, lead)
	if converted {
		crmtest.MarkConverted(t.Context(), t, f.Pool, tenancy.ID(tenantID), id, assignee)
	}
	return id
}

// phoneSeq makes every seeded lead's phone its own: a company's hand-entered leads may not share one.
var phoneSeq atomic.Int64

func UniquePhone() string {
	return fmt.Sprintf("+9198%08d", phoneSeq.Add(1))
}
