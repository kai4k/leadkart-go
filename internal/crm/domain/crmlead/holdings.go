package crmlead

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Holdings is what one member holds on leads: their leads by stage (a stage with none is absent)
// and the pending reminders on those leads, whoever each reminds. It is the read model behind the
// handover summary (ADR 0076 section 5.2): what a leaver leaves behind.
type Holdings struct {
	LeadsByStage     map[string]int
	PendingReminders int
}

// HoldingsReader reads [Holdings]. Read-only; the SQL adapter counts, it never loads aggregates.
type HoldingsReader interface {
	HoldingsOf(ctx context.Context, tenantID tenant.ID, member string) (Holdings, error)
}
