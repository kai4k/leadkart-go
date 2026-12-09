package bridges

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// A phone CRM finds taken when the leads land (a lead that took it after the pre-check) reaches Orders
// as orderscommand.ErrCustomerPhoneTaken, CRM's own error still in the chain: Orders retries the chunk
// on it, never answering a 500.
func TestCustomerLeads_ACRMPhoneClashIsOrdersPhoneTaken(t *testing.T) {
	t.Parallel()
	b := CustomerLeads{Import: crmcommand.NewImportCustomerLeadsHandler(crmleadtest.NewFakeRepository(), time.Now)}
	tid, actor, importID := tenant.ID(uuid.NewString()), bulkimport.Actor{MembershipID: uuid.New()}, uuid.NewString()
	customer := func(name string) []orderscommand.ImportedCustomer {
		return []orderscommand.ImportedCustomer{{LeadID: uuid.NewString(), Profile: orderscommand.CustomerProfile{Name: name, Phone: "+919829012345"}}}
	}
	if err := b.addImported(t.Context(), tid, actor, importID, customer("Sharma Medicals")); err != nil {
		t.Fatalf("first customer: %v", err)
	}
	err := b.addImported(t.Context(), tid, actor, importID, customer("Gupta Pharma"))
	if !errors.Is(err, orderscommand.ErrCustomerPhoneTaken) || !errors.Is(err, crmlead.ErrPhoneTaken) {
		t.Fatalf("a taken phone = %v; want orderscommand.ErrCustomerPhoneTaken wrapping crmlead.ErrPhoneTaken", err)
	}
}
