package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/scheme"
)

type schemeReads struct {
	query.SchemeReadModel
	s *scheme.Scheme
}

func (r schemeReads) GetByID(context.Context, tenancy.ID, scheme.ID) (*scheme.Scheme, error) {
	return r.s, nil
}

type noContacts struct{ query.LeadDirectory }

func (noContacts) Contacts(context.Context, tenancy.ID, []string) (map[string]leadcontact.Contact, error) {
	return map[string]leadcontact.Contact{}, nil
}

type schemeLeads struct{ query.LeadSource }

type schemesOn struct{ query.PolicyReader }

func (schemesOn) ReadPolicy(context.Context, tenancy.ID) (commercepolicy.Versioned, error) {
	v := commercepolicy.Initial()
	v.Policy.Pricing.SchemeEnabled = true
	return v, nil
}

// A caller whose scope sees no lead learns nothing about a scheme's customers.
func TestSchemeQueriesKeepCustomersOutOfScopeHidden(t *testing.T) {
	t.Parallel()
	ctx, none := t.Context(), leadscope.Scope{}
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s, err := scheme.New("s1", "t", scheme.Terms{Name: "10+1", ProductID: "p", SKU: "k", BuyQuantity: 10, FreeQuantity: 1,
		AppliesTo: scheme.AppliesCustomers, CustomerIDs: []string{"l1"}, ValidFrom: day}, "m", day)
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return day }
	reads := schemeReads{s: s}

	view, err := query.NewGetSchemeHandler(reads, schemeLeads{}, noContacts{}, schemesOn{}, now).Handle(ctx, query.GetSchemeQuery{TenantID: "t", Scope: none, ID: "s1"})
	if err != nil || len(view.Customers) != 0 || len(view.Hidden) != 1 {
		t.Fatalf("get: %+v %v", view, err)
	}
	unknown, err := query.NewUnknownSchemeCustomersHandler(schemeLeads{}, noContacts{}).Handle(ctx, query.UnknownSchemeCustomersQuery{TenantID: "t", Scope: none, LeadIDs: []string{"l1"}})
	if err != nil || len(unknown) != 1 {
		t.Fatalf("unknown: %v %v", unknown, err)
	}
	offers, err := query.NewApplicableSchemesHandler(reads, schemeLeads{}, schemesOn{}, now).Handle(ctx, query.ApplicableSchemesQuery{TenantID: "t", Scope: none, CustomerLeadID: "l1", ProductIDs: []string{"p"}})
	if err != nil || len(offers) != 0 {
		t.Fatalf("applicable: %v %v", offers, err)
	}
	page, err := query.NewListSchemesHandler(reads, schemeLeads{}, schemesOn{}, now).Handle(ctx, query.ListSchemesQuery{TenantID: "t", Scope: none,
		Filter: query.SchemeFilter{CustomerID: "l1"}, After: pagination.Cursor{}})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("list: %v %v", page.Items, err)
	}
}
