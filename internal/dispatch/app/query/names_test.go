package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type orderNumbers struct {
	byOrder map[string]string
	calls   int
	asked   []string
}

func (o *orderNumbers) NumberDisplays(_ context.Context, _ tenancy.ID, ids []string) (map[string]string, error) {
	o.calls++
	o.asked = ids
	out := map[string]string{}
	for _, id := range ids {
		if n, ok := o.byOrder[id]; ok {
			out[id] = n
		}
	}
	return out, nil
}

type leadNames struct {
	byLead map[string]string
	calls  int
}

func (l *leadNames) Contacts(_ context.Context, _ tenancy.ID, ids []string) (map[string]leadcontact.Contact, error) {
	l.calls++
	out := map[string]leadcontact.Contact{}
	for _, id := range ids {
		if n, ok := l.byLead[id]; ok {
			out[id] = leadcontact.Contact{Name: n}
		}
	}
	return out, nil
}

func (l *leadNames) SearchByName(context.Context, tenancy.ID, string, int) ([]string, error) {
	return nil, nil
}

func (l *leadNames) SearchByNameAssignedTo(context.Context, tenancy.ID, string, []string, int) ([]string, error) {
	return nil, nil
}

// RW2-2: a note names its order (the human number) and the order's customer, in ONE batched read of
// each for a whole page, never one per row; an order or lead that is gone leaves the name empty.
func TestNotes_NameTheirOrderAndCustomerInOneReadPerPage(t *testing.T) {
	t.Parallel()
	rows := notes(3)
	rows[0].CustomerLeadID, rows[1].CustomerLeadID, rows[2].CustomerLeadID = "lead-a", "lead-b", "lead-a"
	orders := &orderNumbers{byOrder: map[string]string{"o-0": "SO-0412", "o-1": "SO-0413"}}
	leads := &leadNames{byLead: map[string]string{"lead-a": "Gupta Pharma"}}
	page, err := query.NewListConsignmentNotesPageHandler(&fakeNotes{rows: rows}, leadsOf{}, teamOf{}, &customersNamed{}, istDay{}, query.WithNames(orders, leads)).
		Handle(t.Context(), query.ListConsignmentNotesPageQuery{TenantID: tidT, PageSize: 10, Scope: leadscope.All()})
	require.NoError(t, err)
	require.Equal(t, 1, orders.calls)
	require.Equal(t, 1, leads.calls)
	require.Equal(t, "SO-0412", page.Items[0].OrderNumberDisplay)
	require.Equal(t, "Gupta Pharma", page.Items[0].CustomerName)
	require.Empty(t, page.Items[1].CustomerName, "a lead that is gone names nobody")
	require.Empty(t, page.Items[2].OrderNumberDisplay, "an order that is gone has no number")
	require.Equal(t, "Gupta Pharma", page.Items[2].CustomerName)

	repo := consignmentnotetest.NewFakeRepository()
	cn, err := consignmentnote.New(consignmentnote.NewInput{
		ID: "0190a000-0000-7000-8000-0000000000c1", TenantID: tidT, OrderID: "0190a000-0000-7000-8000-0000000000b1",
		CustomerLeadID: leadMe, CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 1,
		CreatedByMembershipID: meM, Now: time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), cn))
	single := query.WithNames(&orderNumbers{byOrder: map[string]string{"0190a000-0000-7000-8000-0000000000b1": "SO-0007"}}, &leadNames{byLead: map[string]string{leadMe: "Sai Chemist"}})
	got, err := query.NewGetConsignmentNoteHandler(repo, single).Handle(t.Context(), query.GetConsignmentNoteQuery{TenantID: tenant.ID(tidT), ConsignmentNoteID: cn.ID()})
	require.NoError(t, err)
	require.Equal(t, "SO-0007", got.OrderNumberDisplay)
	require.Equal(t, "Sai Chemist", got.CustomerName)
	byOrder, err := query.NewGetConsignmentNoteByOrderHandler(repo, single).Handle(t.Context(), query.GetConsignmentNoteByOrderQuery{TenantID: tenant.ID(tidT), OrderID: cn.OrderID()})
	require.NoError(t, err)
	require.Equal(t, "SO-0007", byOrder.OrderNumberDisplay)
}
