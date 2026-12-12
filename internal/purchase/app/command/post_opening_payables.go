package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// OpeningPayableBill is one supplier's open bill or opening difference of an opening_bills import, as
// the importing module (Orders, which owns the kind) judged it: a zero DueOn is BillDate plus TermsDays.
type OpeningPayableBill struct {
	SupplierID      string
	Kind            openingpayable.Kind
	Number          string
	BillDate, DueOn time.Time
	TermsDays       int
	BillAmountPaise *int64
	OpenPaise       int64
}

// ImportOpeningPayablesCommand posts one chunk's supplier bills into TenantID, carrying ImportID.
// Actor is the importing member; OperatorPersonID the LeadKart operator's person instead (ADR 0080):
// exactly one is set.
type ImportOpeningPayablesCommand struct {
	TenantID         tenant.ID
	ImportID         string
	Actor            membership.ID
	OperatorPersonID string
	Bills            []OpeningPayableBill
}

// ImportOpeningPayablesHandler posts what the company owed its suppliers at the cut-over, from an
// opening_bills import chunk: one opening payable per bill, in one statement, joining the transaction on
// ctx (the chunk's, which the bridge requires), so the chunk's receivables and payables commit together.
//
// Deleted by Task X3 with Orders' opening_bills bridge; the opening_payables kind is
// [ImportOpeningPayableRowsHandler].
type ImportOpeningPayablesHandler struct {
	payables openingpayable.Repository
	now      func() time.Time
	newID    func() openingpayable.ID
}

// NewImportOpeningPayablesHandler wires the handler; every dependency is required.
func NewImportOpeningPayablesHandler(payables openingpayable.Repository, now func() time.Time, newID func() openingpayable.ID) ImportOpeningPayablesHandler {
	if payables == nil || now == nil || newID == nil {
		panic("purchase command: NewImportOpeningPayablesHandler requires every dependency")
	}
	return ImportOpeningPayablesHandler{payables: payables, now: now, newID: newID}
}

// ImportOpeningPayablesResult answers the posted payables' ids in the bills' order.
type ImportOpeningPayablesResult struct {
	IDs []openingpayable.ID
}

// Handle posts the bills and answers their ids in the bills' order. A bill the aggregate refuses
// ([openingpayable.ErrInvalid]) posts none.
func (h ImportOpeningPayablesHandler) Handle(ctx context.Context, cmd ImportOpeningPayablesCommand) (*ImportOpeningPayablesResult, error) {
	at := h.now().UTC()
	ps := make([]*openingpayable.OpeningPayable, 0, len(cmd.Bills))
	ids := make([]openingpayable.ID, 0, len(cmd.Bills))
	for i, b := range cmd.Bills {
		p, err := openingpayable.New(openingpayable.NewInput{
			ID: h.newID(), TenantID: cmd.TenantID, SupplierID: b.SupplierID, Kind: b.Kind, Number: b.Number,
			BillDate: b.BillDate, DueOn: b.DueOn, TermsDays: b.TermsDays, BillAmountPaise: b.BillAmountPaise, OpenPaise: b.OpenPaise,
			ImportID: cmd.ImportID, Actor: cmd.Actor, OperatorPersonID: cmd.OperatorPersonID, Now: at,
		})
		if err != nil {
			return nil, fmt.Errorf("purchase import opening payables: bill %d: %w", i, err)
		}
		ps = append(ps, p)
		ids = append(ids, p.ID())
	}
	if len(ps) == 0 {
		return &ImportOpeningPayablesResult{IDs: ids}, nil
	}
	if err := h.payables.AddMany(ctx, cmd.TenantID, ps); err != nil {
		return nil, fmt.Errorf("purchase import opening payables: %w", err)
	}
	return &ImportOpeningPayablesResult{IDs: ids}, nil
}
