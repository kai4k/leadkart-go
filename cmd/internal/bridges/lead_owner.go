package bridges

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// leadOwnerSQL reads the current assignee CRM records on a lead. A module may not read another
// module's schema, so the read lives here, at the composition root (the leadscope bridge precedent).
const leadOwnerSQL = `
SELECT assignee_membership_id
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  id = $2
`

// LeadOwner answers who a customer lead is assigned to, from CRM's own record of it.
type LeadOwner struct {
	Tx *pg.Transactor
}

// OwnerOf returns the member the lead is assigned to; ok is false for an unassigned or unknown lead.
func (b LeadOwner) OwnerOf(ctx context.Context, tenantID tenant.ID, leadID string) (membership.ID, bool, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return "", false, fmt.Errorf("lead owner: parse tenant id %q: %w", tenantID, err)
	}
	lid, err := uuid.Parse(leadID)
	if err != nil {
		return "", false, fmt.Errorf("lead owner: parse lead id %q: %w", leadID, err)
	}
	var owner membership.ID
	found := false
	err = b.Tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		var assignee pgtype.UUID
		qerr := tx.QueryRow(ctx, leadOwnerSQL, pgtype.UUID{Bytes: tid, Valid: true}, pgtype.UUID{Bytes: lid, Valid: true}).Scan(&assignee)
		if errors.Is(qerr, pgx.ErrNoRows) {
			return nil
		}
		if qerr != nil {
			return fmt.Errorf("lead owner: query: %w", qerr)
		}
		if assignee.Valid {
			owner, found = membership.ID(uuid.UUID(assignee.Bytes).String()), true
		}
		return nil
	})
	if err != nil {
		return "", false, err
	}
	return owner, found, nil
}
