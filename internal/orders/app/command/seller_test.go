package command_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval/approvaltest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

// fakeSellers answers a customer lead's assignee from a lead -> member map; a lead not in it is
// unassigned.
type fakeSellers struct {
	assignee map[string]string
	err      error
}

func (f fakeSellers) AssigneeOf(_ context.Context, _ tenancy.ID, lead string) (string, bool, error) {
	a, ok := f.assignee[lead]
	return a, ok, f.err
}

// noSellers is the resolver of the tests that do not look at the credit: every lead unassigned,
// so the order is credited to its creator.
var noSellers = fakeSellers{}

// The owner's pick (sales-targets-design.md Q2): an order is credited to the customer lead's
// assignee at the moment it is created, never to whoever keyed it; an unassigned lead's order is
// the creator's; a resolver that cannot answer fails the approval rather than credit the wrong
// member.
func TestApproveQuotation_CreditsTheCustomersAssignee(t *testing.T) {
	t.Parallel()
	clerk, rep := membership.ID(uuid.NewString()), uuid.NewString()
	assigned, unassigned := uuid.NewString(), uuid.NewString()
	tests := []struct {
		name    string
		lead    string
		sellers fakeSellers
		want    membership.ID
		wantErr bool
	}{
		{"the rep the customer is assigned to, not the clerk who keyed it", assigned, fakeSellers{assignee: map[string]string{assigned: rep}}, membership.ID(rep), false},
		{"an unassigned customer: the creator", unassigned, fakeSellers{assignee: map[string]string{assigned: rep}}, clerk, false},
		{"the assignment cannot be read: no order", assigned, fakeSellers{err: errors.New("down")}, "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tid := tenant.ID(uuid.NewString())
			quotes, orders, numbers := quotationtest.NewFakeRepository(), ordertest.NewFakeRepository(), documentnumbertest.NewFakeAllocator()
			quoteID, err := newCreateQuote(quotes, numbers).Handle(t.Context(), command.CreateQuotationCommand{
				TenantID: tid, CustomerLeadID: tc.lead, Items: []command.QuotationLine{sampleItem()}, CreatedByMembershipID: clerk,
			})
			require.NoError(t, err)
			res, err := newApproveQuoteSelling(quotes, orders, numbers, tc.sellers).Handle(t.Context(), command.ApproveQuotationCommand{
				TenantID: tid, QuotationID: quoteID, ApprovedByMembership: clerk,
			})
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			o, err := orders.GetByID(t.Context(), tid, res.OrderID)
			require.NoError(t, err)
			require.Equal(t, tc.want, o.SellerMembershipID())
			require.Equal(t, clerk, o.CreatedByMembershipID(), "the creator is still the clerk")
		})
	}
}

func TestNewApproveQuotationHandler_NeedsTheSellerResolver(t *testing.T) {
	t.Parallel()
	require.Panics(t, func() {
		command.NewApproveQuotationHandler(fakeUoW{}, quotationtest.NewFakeRepository(), ordertest.NewFakeRepository(),
			approvaltest.NewFakeRepository(), documentnumbertest.NewFakeAllocator(), quotationtest.Policy{}, nil, now, oID)
	})
}
