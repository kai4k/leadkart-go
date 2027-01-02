package bridges_test

import (
	"context"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

type memberRoles []identityquery.MemberWithRoles

func (m memberRoles) ListMembersWithRoles(context.Context, tenancy.ID, []memberid.ID, bool) ([]identityquery.MemberWithRoles, error) {
	return m, nil
}

type holders []memberid.ID

func (h holders) ActiveMembershipsHoldingAny(context.Context, tenancy.ID, []string) ([]memberid.ID, error) {
	return h, nil
}

type leadHolders map[string]bool

func (l leadHolders) Holding(_ context.Context, _ tenancy.ID, members []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, m := range members {
		if l[m] {
			out[m] = true
		}
	}
	return out, nil
}

// The member's rank is Identity's (authority.RankOf, applied in its query); the bridge carries it and
// never computes one. Sellers are the lead managers plus those a lead is assigned to.
func TestTargetsBridge_RankComesFromIdentity(t *testing.T) {
	t.Parallel()
	senior := role.UnmarshalFromDB(role.Snapshot{ID: "r", TenantID: "t", Name: "Lead", HierarchyLevel: 20, IsActive: true})
	b := bridges.TargetPeople{
		People: identityquery.NewTargetPeopleHandler(memberRoles{
			{ID: "m1", PersonID: person.ID("p1"), FirstName: "Asha", LastName: "Rao", Status: "active", ReportsTo: "m0", Roles: []*role.Role{senior}},
			{ID: "m2", PersonID: person.ID("p2"), FirstName: "Ben", Status: "inactive"},
		}),
		Holders: identityquery.NewActiveHoldersOfHandler(holders{"m1"}),
		Owners:  crmquery.NewLeadOwnersAmongHandler(leadHolders{"m3": true}),
	}

	got, err := b.Members(t.Context(), "t", nil, true)
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, 20, got[0].Rank)
	require.Equal(t, "Asha Rao", got[0].Name)
	require.Equal(t, "m0", got[0].ReportsTo)
	require.True(t, got[0].Active)
	require.Equal(t, 99, got[1].Rank)
	require.False(t, got[1].Active)

	sellers, err := b.Sellers(t.Context(), "t", []string{"m1", "m2", "m3"})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"m1": true, "m3": true}, sellers)
}

type leadReads struct{ assignee map[string]string }

func (l leadReads) AssigneeOf(_ context.Context, _ tenancy.ID, id crmlead.ID) (string, error) {
	a, ok := l.assignee[id.String()]
	if !ok {
		return "", crmquery.ErrLeadNotFound
	}
	return a, nil
}

func (l leadReads) IDsAssignedTo(_ context.Context, _ tenancy.ID, members []string) ([]string, error) {
	var out []string
	for id, a := range l.assignee {
		for _, m := range members {
			if a == m {
				out = append(out, id)
			}
		}
	}
	return out, nil
}

type orderLeads map[string]string

func (o orderLeads) LeadOfOrder(_ context.Context, _ tenancy.ID, id string) (ordersquery.LeadOfOrderResult, error) {
	l, ok := o[id]
	return ordersquery.LeadOfOrderResult{LeadID: l, Found: ok}, nil
}

type oneOrder ordersquery.LeadOfOrderResult

func (o oneOrder) LeadOfOrder(context.Context, tenancy.ID, string) (ordersquery.LeadOfOrderResult, error) {
	return ordersquery.LeadOfOrderResult(o), nil
}

// A note is opened by hand only for packed goods; goods are sent again only while all of them are out.
func TestOrderShipmentBridge(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		state            string
		returned         bool
		awaits, stillOut bool
	}{
		{state: "quotation"}, {state: "confirmed"}, {state: "cancelled"},
		{state: "packed", awaits: true}, {state: "invoiced", awaits: true},
		{state: "dispatched", stillOut: true}, {state: "dispatched", returned: true},
		{state: "delivered"},
	} {
		o := bridges.OrderLeads{Query: ordersquery.NewLeadOfOrderHandler(oneOrder{Found: true, State: c.state, GoodsReturned: c.returned})}
		got, err := o.OrderShipment(t.Context(), "t", "o1")
		require.NoError(t, err)
		require.Equal(t, c.awaits, got.AwaitsNote, c.state)
		require.Equal(t, c.stillOut, got.OutAndUnreturned, c.state)
		require.Equal(t, c.returned, got.Returned, c.state)
	}
}

// The lead scope's data is CRM's and Orders' answers, converted; the bridge holds no SQL.
func TestLeadScopeBridge_NoSQL(t *testing.T) {
	t.Parallel()
	a := bridges.LeadAssignments{Query: crmquery.NewLeadAssignmentsHandler(leadReads{assignee: map[string]string{"l1": "m1", "l2": ""}})}
	ids, err := a.LeadIDsAssignedTo(t.Context(), "t", []string{"m1"})
	require.NoError(t, err)
	require.Equal(t, []string{"l1"}, ids)
	assignee, found, err := a.AssigneeOf(t.Context(), "t", "l2")
	require.NoError(t, err)
	require.True(t, found)
	require.Empty(t, assignee)
	_, found, err = a.AssigneeOf(t.Context(), "t", "unknown")
	require.NoError(t, err)
	require.False(t, found)

	o := bridges.OrderLeads{Query: ordersquery.NewLeadOfOrderHandler(orderLeads{"o1": "l1"})}
	lead, found, err := o.LeadOfOrder(t.Context(), "t", "o1")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "l1", lead)
	_, found, err = o.LeadOfOrder(t.Context(), "t", "nope")
	require.NoError(t, err)
	require.False(t, found)

	f, err := parser.ParseFile(token.NewFileSet(), "lead_scope.go", nil, parser.ImportsOnly)
	require.NoError(t, err)
	for _, imp := range f.Imports {
		require.False(t, strings.Contains(imp.Path.Value, "pgx") || strings.Contains(imp.Path.Value, "database/sql"), "lead_scope.go imports %s", imp.Path.Value)
	}
}

type productFacts []inventoryquery.ProductFact

func (p productFacts) ProductFacts(_ context.Context, _ tenancy.ID, ids []string) ([]inventoryquery.ProductFact, error) {
	var out []inventoryquery.ProductFact
	for _, f := range p {
		for _, id := range ids {
			if f.ProductID == id {
				out = append(out, f)
			}
		}
	}
	return out, nil
}

// The bridge answers the catalogue as it is: a product imported without a GST rate is GSTRateSet false
// (never a 0% rate), and one the company does not have is Purchase's ErrProductNotFound.
func TestPurchaseProducts_AnswersTheCatalogueAsItIs(t *testing.T) {
	t.Parallel()
	b := bridges.PurchaseProducts{Query: inventoryquery.NewProductFactsHandler(productFacts{
		{ProductID: "p1", Name: "Imported", Active: true},
		{ProductID: "p2", Name: "Rated", HSN: "3004", GSTRateBps: 1200, GSTRateSet: true, Active: true},
	})}
	got, err := b.Product(t.Context(), "t", "p1")
	require.NoError(t, err)
	require.Equal(t, purchasecommand.ItemFacts{Name: "Imported", Active: true}, got)
	got, err = b.Product(t.Context(), "t", "p2")
	require.NoError(t, err)
	require.Equal(t, purchasecommand.ItemFacts{Name: "Rated", HSN: "3004", GSTRateBps: 1200, GSTRateSet: true, Active: true}, got)
	_, err = b.Product(t.Context(), "t", "gone")
	require.ErrorIs(t, err, purchasecommand.ErrProductNotFound)
}
