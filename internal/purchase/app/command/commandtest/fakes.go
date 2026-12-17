// Package commandtest holds the in-memory fakes of the purchase commands' ports (ADR 0062: fakes beside the code they
// stand in for).
package commandtest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill/billtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable/openingpayabletest"
)

// FakeTargetParties is an in-memory [command.TargetReader] over the bill and opening payable fakes.
type FakeTargetParties struct {
	Bills    *billtest.FakeRepository
	Openings *openingpayabletest.FakeRepository
}

var _ command.TargetReader = FakeTargetParties{}

// TargetParties satisfies [command.TargetPartyReader]: the supplier of each named row the fakes hold.
func (f FakeTargetParties) TargetParties(_ context.Context, _ tenant.ID, billIDs, openingIDs []string) (map[string]string, map[string]string, error) {
	bills, openings := map[string]string{}, map[string]string{}
	for _, id := range billIDs {
		if b, ok := f.Bills.Bills[bill.ID(id)]; ok {
			bills[id] = b.SupplierID()
		}
	}
	for _, id := range openingIDs {
		if o, ok := f.Openings.Store[openingpayable.ID(id)]; ok {
			openings[id] = o.SupplierID()
		}
	}
	return bills, openings, nil
}

// TargetBalances satisfies [command.TargetBalanceReader]: the balance of each named row the fakes hold, as it stands.
func (f FakeTargetParties) TargetBalances(_ context.Context, _ tenant.ID, billIDs, openingIDs []string) (map[string]bill.Balance, map[string]openingpayable.Balance, error) {
	bills, openings := map[string]bill.Balance{}, map[string]openingpayable.Balance{}
	for _, id := range billIDs {
		if b, ok := f.Bills.Bills[bill.ID(id)]; ok {
			bills[id] = b.Balance()
		}
	}
	for _, id := range openingIDs {
		if o, ok := f.Openings.Store[openingpayable.ID(id)]; ok {
			openings[id] = o.Balance()
		}
	}
	return bills, openings, nil
}
