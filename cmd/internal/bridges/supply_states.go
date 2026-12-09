package bridges

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// leadPartySQL reads what CRM records on a customer lead that a sale's GST needs: its name and its
// state, a GST state code picked from the one list (common/gststate), NULL when none is recorded. A
// module may not read another module's schema, so the read lives here, at the composition root (the
// lead-owner precedent).
const leadPartySQL = `
SELECT contact_name, state_code
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  id = $2
`

// SupplyStates answers Orders' question (which two parties is this sale taxed between, PUR-I26) from
// Identity's company record (the first two digits of its GSTIN, the state on its address) and CRM's
// lead (its recorded state code).
type SupplyStates struct {
	Tenants tenant.Repository
	Tx      *pg.Transactor
}

var _ orderscommand.SupplyStatesReader = SupplyStates{}

// Seller answers the company as recorded: GSTState "" without a GSTIN. It never fills a state from
// another field: Orders refuses a sale with a party's field missing (GOR-I1, GOR-I2).
func (b SupplyStates) Seller(ctx context.Context, tenantID tenant.ID) (quotation.Seller, error) {
	t, err := b.Tenants.GetByID(ctx, tenantID)
	if err != nil {
		return quotation.Seller{}, fmt.Errorf("supply states: company: %w", err)
	}
	out := quotation.Seller{ID: tenantID.String(), Name: t.DisplayName(), HasState: t.AdminContact().Address().StateCode() != ""}
	if g := t.Statutory().GST(); !g.IsZero() {
		out.GSTState = fmt.Sprintf("%02d", g.StateCode())
	}
	return out, nil
}

// Buyer answers the customer lead as recorded, joining the transaction in ctx when there is one; a
// lead the company does not have (or not a lead id) answers a buyer with no state, which the
// handler refuses on its own terms.
func (b SupplyStates) Buyer(ctx context.Context, tenantID tenant.ID, leadID string) (quotation.Buyer, error) {
	out := quotation.Buyer{LeadID: leadID}
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return quotation.Buyer{}, fmt.Errorf("supply states: parse tenant id %q: %w", tenantID, err)
	}
	lid, err := uuid.Parse(leadID)
	if err != nil {
		return out, nil
	}
	var state *string
	err = b.Tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		qerr := tx.QueryRow(ctx, leadPartySQL, pgtype.UUID{Bytes: tid, Valid: true}, pgtype.UUID{Bytes: lid, Valid: true}).Scan(&out.Name, &state)
		if errors.Is(qerr, pgx.ErrNoRows) {
			return nil
		}
		if qerr != nil {
			return fmt.Errorf("supply states: lead: %w", qerr)
		}
		return nil
	})
	if err != nil {
		return quotation.Buyer{}, err
	}
	if state != nil {
		out.State = *state
	}
	return out, nil
}
