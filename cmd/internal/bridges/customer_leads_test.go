package bridges_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount/customeraccounttest"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// AddImported is one part of the chunk's transaction: run on its own, a lead would commit apart from
// its account. Without a transaction in ctx it fails closed before touching CRM.
func TestCustomerLeadsBridge_RefusesWithoutATransaction(t *testing.T) {
	t.Parallel()
	err := bridges.CustomerLeads{}.AddImported(t.Context(), tenant.ID(uuid.NewString()), bulkimport.Actor{MembershipID: uuid.New()},
		uuid.NewString(), []orderscommand.ImportedCustomer{{LeadID: uuid.NewString(), Profile: orderscommand.CustomerProfile{Name: "Sharma"}}})
	require.ErrorIs(t, err, pg.ErrNoActiveTx)
}

// crmLeads lands customers the way the bridge does (LeadProfile, then crmlead.NewImported) and keeps
// each lead, so a test can hold Orders' answer against CRM's own.
type crmLeads struct{ leads map[string]*crmlead.CrmLead }

func (crmLeads) PhonesTaken(context.Context, tenant.ID, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

func (c crmLeads) AddImported(_ context.Context, tid tenant.ID, actor bulkimport.Actor, importID string, leads []orderscommand.ImportedCustomer) error {
	for _, l := range leads {
		lead, err := crmlead.NewImported(crmlead.ID(l.LeadID), tid, bridges.LeadProfile(l.Profile), importID,
			actor.MembershipID.String(), uuid.Nil, time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC))
		if err != nil {
			return err
		}
		c.leads[l.LeadID] = lead
	}
	return nil
}

type passUoW struct{}

func (passUoW) WithinTenantTx(ctx context.Context, _ string, fn func(context.Context) error) error {
	return fn(ctx)
}

type noKeys struct{}

func (noKeys) Known(context.Context, tenancy.ID, bulkimport.Kind, []string) (map[string]bulkimport.Known, error) {
	return map[string]bulkimport.Known{}, nil
}

func (noKeys) Land(context.Context, tenancy.ID, uuid.UUID, bulkimport.Kind, bulkimport.Actor, bulkimport.Landing) (int, error) {
	return 0, nil
}

type dropEvents struct{}

func (dropEvents) EnqueueInTx(context.Context, ...ordersevents.Event) error { return nil }

type openBudget struct{}

func (openBudget) Allow(string) (bool, time.Duration) { return true, 0 }

// Orders decides a customer's gaps before CRM sees the lead (a dry run writes none); CRM's
// MissingFields is what every later read shows. They are one answer: every customer Orders accepts is
// a lead CRM accepts, with the gaps Orders reported.
func TestCustomerLeadsBridge_OrdersGapsAreCRMsGaps(t *testing.T) {
	t.Parallel()
	crm := crmLeads{leads: map[string]*crmlead.CrmLead{}}
	n := 0
	h := orderscommand.NewImportCustomerAccountsHandler(passUoW{}, crm, customeraccounttest.NewFakeRepository(), noKeys{},
		dropEvents{}, openBudget{}, time.Now,
		func() string { n++; return fmt.Sprintf("01923400-0000-7000-8000-%012d", n) }, uuid.New)
	rows := []orderscommand.ImportCustomerRow{
		{Key: "C1", Name: "Sharma Medicals", Phone: "9829012345", Pincode: "302001", AddressLine1: "12 MI Road", State: "08"},
		{Key: "C2", Name: "Gupta Pharma"},
		{Key: "C3", Name: "Mehta Drugs", Phone: "12345", Pincode: "000000", AddressLine2: "Only line 2", GSTIN: "27ABCDE1234F1Z5",
			PAN: "abcpe1234f", Email: "a@b.in", DrugLicenceNumbers: "20B-1", BusinessType: "PCD", MedicineSystem: "Ayurvedic",
			ContactPerson: "Ravi", City: "Pune", District: "Pune"},
		{Key: "C4", Name: "Jain Medicos", State: "Ladakh", AddressLine1: "Main Bazaar"},
	}
	res, err := h.Handle(t.Context(), orderscommand.ImportCustomerAccountsCommand{
		TenantID: tenant.ID("01923400-0000-7000-8000-aaaaaaaa0001"), Actor: bulkimport.Actor{MembershipID: uuid.New()},
		CommandID: uuid.New(), Request: bulkimport.LandingRequest[orderscommand.ImportCustomerRow]{ImportID: uuid.New(), Rows: rows},
	})
	require.NoError(t, err)
	require.Len(t, crm.leads, len(rows))
	for _, r := range res.Rows {
		lead := crm.leads[r.ID]
		require.NotNil(t, lead, r.SourceKey)
		require.Equal(t, lead.MissingFields(), nilIfEmpty(r.MissingFields), r.SourceKey)
		require.Equal(t, r.State == bulkimport.StateCreated, len(lead.MissingFields()) == 0, r.SourceKey)
	}
}

func nilIfEmpty[T any](s []T) []T {
	if len(s) == 0 {
		return nil
	}
	return s
}
