package adapters

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// AccountCapacity is a company's room to buy, read from its account as every other early refusal reads it. Implements
// [command.CapacityReader].
type AccountCapacity struct {
	account query.GetLeadAccountHandler
}

// NewAccountCapacity wires the reader.
func NewAccountCapacity(account query.GetLeadAccountHandler) AccountCapacity {
	return AccountCapacity{account: account}
}

var _ command.CapacityReader = AccountCapacity{}

// Capacity is what the allowance and today's cap still hold; nil is no limit.
func (c AccountCapacity) Capacity(ctx context.Context, tenant platformlead.TenantID) (command.Capacity, error) {
	v, err := c.account.Handle(ctx, query.GetLeadAccountQuery{TenantID: leadaccount.TenantID(tenant.String())})
	if err != nil {
		return command.Capacity{}, fmt.Errorf("account capacity: %w", err)
	}
	room := command.Capacity{AllowanceLeft: v.AllowanceLeft()}
	if v.DailyCap != nil {
		left := max(*v.DailyCap-v.UsedToday, 0)
		room.DailyLeft = &left
	}
	return room, nil
}
