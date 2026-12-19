package bridges_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
)

const convTenant = tenant.ID("0190a000-0000-7000-8000-00000000c0de")

type rankedFacts struct {
	got  []string
	rows []identityquery.RankedHolder
}

func (f *rankedFacts) ActiveHoldersWithRank(_ context.Context, _ tenant.ID, perms []string) ([]identityquery.RankedHolder, error) {
	f.got = perms
	return f.rows, nil
}

type treeFacts struct {
	tenant tenancy.ID
	member string
	up     []hierarchy.Node
}

func (f *treeFacts) Ancestors(_ context.Context, tid tenancy.ID, member string) ([]hierarchy.Node, error) {
	f.tenant, f.member = tid, member
	return f.up, nil
}

type initialPolicy struct{}

func (initialPolicy) ReadPolicy(context.Context, tenant.ID) (commercepolicy.Versioned, error) {
	return commercepolicy.Initial(), nil
}

// The holders bridge carries the permissions to Identity's query and the ids and ranks back.
func TestApproverHolders_ConvertIdentitysAnswer(t *testing.T) {
	t.Parallel()
	f := &rankedFacts{rows: []identityquery.RankedHolder{{ID: "m-1", Rank: 20}, {ID: "m-2", Rank: 10}}}
	b := bridges.ApproverHolders{Query: identityquery.NewRankedHoldersHandler(f)}

	got, err := b.ActiveHoldersWithRank(t.Context(), convTenant, []string{"a", "b"})

	require.NoError(t, err)
	require.Equal(t, []ordersquery.RankedHolder{{ID: "m-1", Rank: 20}, {ID: "m-2", Rank: 10}}, got)
	require.Equal(t, []string{"a", "b"}, f.got)
}

// The ancestors bridge asks Identity about the same tenant and member, and returns its nodes as they are.
func TestApproverAncestors_ConvertTheRequest(t *testing.T) {
	t.Parallel()
	f := &treeFacts{up: []hierarchy.Node{{ID: "boss", Depth: 1}}}
	b := bridges.ApproverAncestors{Query: identityquery.NewAncestorsHandler(f)}

	got, err := b.Ancestors(t.Context(), tenancy.ID(convTenant.String()), "rep")

	require.NoError(t, err)
	require.Equal(t, f.up, got)
	require.Equal(t, tenancy.ID(convTenant.String()), f.tenant)
	require.Equal(t, "rep", f.member)
}

// The Notifications ask reaches Orders' rule intact (kind, value, requester, rank) and the answer is the
// member to tell; a kind Orders does not know is refused.
func TestApprovers_CarryTheAskToOrdersRule(t *testing.T) {
	t.Parallel()
	holders := &rankedFacts{rows: []identityquery.RankedHolder{{ID: "manager", Rank: 20}}}
	tree := &treeFacts{up: []hierarchy.Node{{ID: "manager", Depth: 1}}}
	b := bridges.Approvers{Nearest: ordersquery.NewNearestApproverHandler(
		bridges.ApproverHolders{Query: identityquery.NewRankedHoldersHandler(holders)},
		bridges.ApproverAncestors{Query: identityquery.NewAncestorsHandler(tree)},
		initialPolicy{})}

	to, err := b.NearestApprover(t.Context(), notificationscommand.ApprovalAsk{
		TenantID: convTenant, Kind: string(approval.KindDiscount), Requester: "rep", RequesterRank: 50, Value: 500})

	require.NoError(t, err)
	require.Equal(t, membership.ID("manager"), to)
	require.Equal(t, "rep", tree.member)
	require.Contains(t, holders.got, permission.IdentityPermissions.Orders.Discounts.Approve)

	_, err = b.NearestApprover(t.Context(), notificationscommand.ApprovalAsk{TenantID: convTenant, Kind: "refund", Requester: "rep"})
	require.ErrorIs(t, err, approval.ErrInvalid)
}

type partyFacts struct {
	calls int
	party crmquery.LeadParty
	err   error
}

func (f *partyFacts) LeadParty(context.Context, tenant.ID, crmlead.ID) (crmquery.LeadParty, error) {
	f.calls++
	return f.party, f.err
}

func supplyStates(t *testing.T, leads *partyFacts) (bridges.SupplyStates, *tenant.Tenant) {
	t.Helper()
	repo := tenanttest.NewFakeRepository()
	tn := newTenant(t)
	require.NoError(t, repo.Add(t.Context(), tn))
	return bridges.SupplyStates{Company: identityquery.NewCompanyGSTHandler(repo), Leads: crmquery.NewLeadPartyHandler(leads)}, tn
}

// The seller is the company as recorded: no GSTIN and no address state answer no state, never a guess.
func TestSupplyStates_SellerIsTheCompanyAsRecorded(t *testing.T) {
	t.Parallel()
	b, tn := supplyStates(t, &partyFacts{})

	got, err := b.Seller(t.Context(), tn.ID())

	require.NoError(t, err)
	require.Equal(t, tn.ID().String(), got.ID)
	require.Equal(t, tn.DisplayName(), got.Name)
	require.Empty(t, got.GSTState)
	require.False(t, got.HasState)
}

// A buyer with no lead id is answered without a read; a lead CRM has not found has no name and no state;
// a found lead carries both.
func TestSupplyStates_BuyerComesFromCRMsLead(t *testing.T) {
	t.Parallel()
	leads := &partyFacts{party: crmquery.LeadParty{Name: "Sharma Medical", StateCode: "27"}}
	b, tn := supplyStates(t, leads)

	empty, err := b.Buyer(t.Context(), tn.ID(), "")
	require.NoError(t, err)
	require.Empty(t, empty.State)
	require.Empty(t, empty.LeadID)
	require.Zero(t, leads.calls, "an empty lead id reads nothing")

	found, err := b.Buyer(t.Context(), tn.ID(), "0190a000-0000-7000-8000-0000000000aa")
	require.NoError(t, err)
	require.Equal(t, "Sharma Medical", found.Name)
	require.Equal(t, "27", found.State)
	require.Equal(t, "0190a000-0000-7000-8000-0000000000aa", found.LeadID)

	leads.err = crmquery.ErrLeadNotFound
	missing, err := b.Buyer(t.Context(), tn.ID(), "0190a000-0000-7000-8000-0000000000bb")
	require.NoError(t, err)
	require.Empty(t, missing.Name)
	require.Empty(t, missing.State)
}

type holdersFacts struct{ got []string }

func (f *holdersFacts) ActiveMembershipsHoldingAny(_ context.Context, _ tenant.ID, perms []string) ([]membership.ID, error) {
	f.got = perms
	return []membership.ID{"m-1"}, nil
}

// Each alert asks Identity for exactly its permission set: the administrators and the holders of the
// permission that does the work (design §4.1; the sets are parked for an owner ruling).
func TestAlertRecipients_AskForTheirPermissionSets(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	admin := p.Meta.TenantAdmin
	cases := []struct {
		name string
		ask  func(h identityquery.ActiveHoldersOfHandler) ([]membership.ID, error)
		want []string
	}{
		{"stock", func(h identityquery.ActiveHoldersOfHandler) ([]membership.ID, error) {
			return bridges.StockAlertRecipients{Holders: h}.StockAlertRecipients(t.Context(), convTenant)
		}, []string{admin, p.Inventory.Stock.Manage}},
		{"accounts", func(h identityquery.ActiveHoldersOfHandler) ([]membership.ID, error) {
			return bridges.ReceivableAlertRecipients{Holders: h}.AccountsRecipients(t.Context(), convTenant)
		}, []string{admin, p.Orders.Credit.Manage, p.Orders.Cheques.Reconcile}},
		{"purchase orders", func(h identityquery.ActiveHoldersOfHandler) ([]membership.ID, error) {
			return bridges.PurchaseAlertRecipients{Holders: h}.OrderAlertRecipients(t.Context(), convTenant)
		}, []string{admin, p.Purchase.Orders.Read}},
		{"purchase payments", func(h identityquery.ActiveHoldersOfHandler) ([]membership.ID, error) {
			return bridges.PurchaseAlertRecipients{Holders: h}.PaymentAlertRecipients(t.Context(), convTenant)
		}, []string{admin, p.Purchase.Payments.Read}},
		{"purchase job work", func(h identityquery.ActiveHoldersOfHandler) ([]membership.ID, error) {
			return bridges.PurchaseAlertRecipients{Holders: h}.JobWorkAlertRecipients(t.Context(), convTenant)
		}, []string{admin, p.Purchase.JobWork.Read}},
		{"marketplace allowance", func(h identityquery.ActiveHoldersOfHandler) ([]membership.ID, error) {
			return bridges.MarketplaceAlertRecipients{Holders: h}.MarketplaceAlertRecipients(t.Context(), convTenant)
		}, []string{admin, p.Marketplace.Leads.Purchase}}, // the administrators hold the permission by implication: they are told too
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := &holdersFacts{}
			got, err := c.ask(identityquery.NewActiveHoldersOfHandler(f))
			require.NoError(t, err)
			require.Equal(t, []membership.ID{"m-1"}, got)
			require.ElementsMatch(t, c.want, f.got)
		})
	}
}
