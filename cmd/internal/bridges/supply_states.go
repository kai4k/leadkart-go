package bridges

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// leadStateSQL reads the state CRM records on a customer lead. A module may not read another module's
// schema, so the read lives here, at the composition root (the lead-owner precedent).
const leadStateSQL = `
SELECT state
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  id = $2
`

// SupplyStates answers Orders' question (which two states is this sale taxed between, PUR-I26) from
// Identity's company record (the first two digits of its GSTIN) and CRM's lead (its state, as typed).
type SupplyStates struct {
	Tenants tenant.Repository
	Tx      *pg.Transactor
}

var _ orderscommand.SupplyStatesReader = SupplyStates{}

// SupplyStates answers the company's and the customer lead's GST state codes; "" for a company
// without a GSTIN, and for a lead whose state is empty, unknown or not a state the catalogue names.
func (b SupplyStates) SupplyStates(ctx context.Context, tenantID tenant.ID, leadID string) (company, customer string, err error) {
	t, err := b.Tenants.GetByID(ctx, tenantID)
	if err != nil {
		return "", "", fmt.Errorf("supply states: company: %w", err)
	}
	if g := t.Statutory().GST(); !g.IsZero() {
		company = fmt.Sprintf("%02d", g.StateCode())
	}
	typed, err := b.leadState(ctx, tenantID, leadID)
	if err != nil {
		return "", "", err
	}
	return company, StateCodeOf(typed), nil
}

func (b SupplyStates) leadState(ctx context.Context, tenantID tenant.ID, leadID string) (string, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return "", fmt.Errorf("supply states: parse tenant id %q: %w", tenantID, err)
	}
	lid, err := uuid.Parse(leadID)
	if err != nil {
		return "", nil // not a lead id: no state (the handler refuses the lead on its own terms)
	}
	var state string
	err = b.Tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		qerr := tx.QueryRow(ctx, leadStateSQL, pgtype.UUID{Bytes: tid, Valid: true}, pgtype.UUID{Bytes: lid, Valid: true}).Scan(&state)
		if errors.Is(qerr, pgx.ErrNoRows) {
			return nil
		}
		if qerr != nil {
			return fmt.Errorf("supply states: lead: %w", qerr)
		}
		return nil
	})
	return state, err
}

// StateCodeOf reads a state as people type it on a lead (a GST code "29", a two-letter code "KA" or a
// name "Karnataka") as its GST state code; "" when it names no state in the catalogue.
func StateCodeOf(typed string) string {
	for _, find := range []func(string) (gststate.State, error){gststate.ByCode, gststate.ByAlpha, gststate.ByName} {
		if s, err := find(typed); err == nil {
			return s.GSTCode
		}
	}
	return ""
}
