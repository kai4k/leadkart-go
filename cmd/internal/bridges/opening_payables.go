package bridges

import (
	"context"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// OpeningPayables binds Orders' view of Purchase in an opening_bills import
// (orderscommand.OpeningPayables) to Purchase's handlers. The chunk's transaction is Orders' (ADR 0072,
// 0081): the customers' receivables, the suppliers' payables, the ledger's claims and the chunk's event
// commit or roll back together. Land fails closed with [pg.ErrNoActiveTx] without one (a payable
// committed apart from the chunk would outlive a rollback of it and post twice on the rerun).
type OpeningPayables struct {
	Import purchasecommand.ImportOpeningPayablesHandler
	Terms  purchasequery.SupplierTermsHandler
}

var _ orderscommand.OpeningPayables = OpeningPayables{}

// Land posts the suppliers' bills as opening payables and answers their ids in the bills' order.
func (b OpeningPayables) Land(ctx context.Context, tenantID tenant.ID, actor bulkimport.Actor, importID string, bills []orderscommand.SupplierBill) ([]string, error) {
	if err := pg.RequireTx(ctx); err != nil {
		return nil, err
	}
	return b.land(ctx, tenantID, actor, importID, bills)
}

// land is Land once the transaction is known to be there.
func (b OpeningPayables) land(ctx context.Context, tenantID tenant.ID, actor bulkimport.Actor, importID string, bills []orderscommand.SupplierBill) ([]string, error) {
	if len(bills) == 0 {
		return []string{}, nil
	}
	cmd := purchasecommand.ImportOpeningPayablesCommand{TenantID: tenantID, ImportID: importID,
		Bills: make([]purchasecommand.OpeningPayableBill, 0, len(bills))}
	if actor.MembershipID != uuid.Nil {
		cmd.Actor = membership.ID(actor.MembershipID.String())
	}
	if actor.OperatorPersonID != uuid.Nil {
		cmd.OperatorPersonID = actor.OperatorPersonID.String()
	}
	for _, bl := range bills {
		cmd.Bills = append(cmd.Bills, purchasecommand.OpeningPayableBill{SupplierID: bl.SupplierID, Kind: openingpayable.Kind(bl.Kind),
			Number: bl.Number, BillDate: bl.BillDate, DueOn: bl.DueOn, TermsDays: bl.TermsDays, BillAmountPaise: bl.BillAmountPaise,
			OpenPaise: bl.OpenPaise})
	}
	res, err := b.Import.Handle(ctx, cmd)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(res.IDs))
	for i, id := range res.IDs {
		out[i] = id.String()
	}
	return out, nil
}

// SupplierTerms answers supplier id → the days its bill is due after, through the transaction on ctx
// when there is one.
func (b OpeningPayables) SupplierTerms(ctx context.Context, tenantID tenant.ID, supplierIDs []string) (map[string]int, error) {
	return b.Terms.Handle(ctx, purchasequery.SupplierTermsQuery{TenantID: tenantID, SupplierIDs: supplierIDs})
}
