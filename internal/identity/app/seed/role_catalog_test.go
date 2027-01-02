package seed_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	"github.com/leadkart/leadkart-go/internal/identity/app/seed"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// testNow is the deterministic instant test fixtures pass to domain
// factories + mutators per the clock-injection refactor.
var testNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

func TestDefaultRoleCatalog_CompanyOwnerCarriesTenantAdmin(t *testing.T) {
	t.Parallel()
	specs := seed.DefaultRoleCatalog()
	idx := slices.IndexFunc(specs, func(s seed.RoleSpec) bool {
		return s.Name == role.SystemRoles.Tenant.CompanyOwner
	})
	if idx < 0 {
		t.Fatal("CompanyOwner spec missing")
	}
	owner := specs[idx]
	if !owner.IsSystemDefault {
		t.Fatalf("CompanyOwner.IsSystemDefault: got false want true")
	}
	if owner.HierarchyLevel != 0 {
		t.Fatalf("CompanyOwner.HierarchyLevel: got %d want 0", owner.HierarchyLevel)
	}
	if !slices.Contains(owner.Permissions, permission.IdentityPermissions.Meta.TenantAdmin) {
		t.Fatalf("CompanyOwner missing Meta.TenantAdmin permission: got %v", owner.Permissions)
	}
}

// TestDefaultRoleCatalog_OperationalRolesCarryInventoryGrants pins the
// ADR 0061 amendment 1 Inventory grant policy + the Phase C.2 Tasks
// grant policy (BRD §6.8): every tenant role gets baseline Read +
// Manage on tasks.work_items; manager-tier + OfficeAdministrator +
// CompanyOwner additionally get ReadAll + Reassign.
//
// Inventory grants:
//   - PurchaseManager → Catalog.Manage + Stock.Manage
//   - SalesManager + OfficeAdministrator → Catalog.Read + Stock.Read
//   - all others: none
//
// Tasks grants:
//   - tasksMember = Read + Manage (every non-Owner role)
//   - tasksManager = Read + ReadAll + Manage + Reassign (Administrator,
//     SeniorManager, OfficeAdministrator, SalesManager, PurchaseManager,
//     DispatchManager, HrManager — i.e. every *Manager + Administrator +
//     OfficeAdministrator)
func TestDefaultRoleCatalog_OperationalRolesCarryInventoryGrants(t *testing.T) {
	t.Parallel()
	specs := seed.DefaultRoleCatalog()
	p := permission.IdentityPermissions
	tasksMember := []string{p.Tasks.WorkItems.Read, p.Tasks.WorkItems.Manage}
	tasksTeam := []string{
		p.Tasks.WorkItems.Read, p.Tasks.WorkItems.ReadTeam,
		p.Tasks.WorkItems.Manage, p.Tasks.WorkItems.Reassign,
	}
	dispatchOps := []string{p.Dispatch.ConsignmentNotes.Read, p.Dispatch.ConsignmentNotes.Manage}
	ordersFull := []string{
		p.Orders.Quotations.Read, p.Orders.Quotations.Manage,
		p.Orders.Orders.Read, p.Orders.Orders.Manage,
		p.Orders.Payments.Read, p.Orders.Payments.Record,
		p.Orders.Invoices.Read,
		p.Orders.PriceLists.Read,
	}
	ordersExec := []string{
		p.Orders.Quotations.Read, p.Orders.Quotations.Manage,
		p.Orders.Orders.Read,
		p.Orders.Payments.Read, p.Orders.Payments.Record,
		p.Orders.Invoices.Read,
		p.Orders.PriceLists.Read,
	}
	ordersRead := []string{
		p.Orders.Quotations.Read, p.Orders.Orders.Read,
		p.Orders.Payments.Read, p.Orders.Invoices.Read,
		p.Orders.PriceLists.Read,
	}
	elevation := []string{p.Meta.RequestPermissionElevation}
	directory := []string{p.Users.View, p.Roles.View}
	approver := []string{p.Roles.Approve}
	crmExec := []string{p.Crm.Leads.Read, p.Crm.Leads.Manage}
	crmLead := slices.Concat(crmExec, []string{p.Crm.Leads.ReadTeam, p.Crm.Leads.Assign})
	crmManager := slices.Concat(crmLead, []string{p.Crm.Leads.ReadUnassigned}) // no read_all (V4)
	invRead := []string{p.Inventory.Catalog.Read, p.Inventory.Stock.Read}
	// Which orders and quotations a role sees is its permissions (ADR 0075/0076): none of these =
	// the records on the caller's own leads; team = plus the reporting tree; all = everything.
	ordersTeamScope := []string{p.Orders.Quotations.ReadTeam, p.Orders.Orders.ReadTeam}
	// the team-scope roles also set their reports' monthly sales targets
	targetsSet := []string{p.Orders.Targets.Manage, p.Analytics.ActivityTargets.Manage}
	activityOwn := []string{p.Reports.Performance.View}
	activityTeam := []string{p.Reports.Performance.View, p.Reports.Performance.ViewTeam}
	performanceManager := []string{p.Reports.Performance.Export, p.Reports.Leaderboard.View, p.Reports.Marketplace.View, p.Reports.Marketplace.Export}
	accountsRead := []string{
		p.Orders.Orders.Read, p.Orders.Orders.ReadAll,
		p.Orders.Payments.Read, p.Orders.Payments.Record, p.Orders.Invoices.Read,
	}
	// Discount and write-off approvals (approvals design 2026-11-29): the sales chain above a rep decides
	// discounts (and may type a line's rate where the company allows it); the accounts function posts
	// write-offs and its manager decides them.
	discounts := []string{p.Orders.Discounts.Approve, p.Orders.Quotations.OverrideRate}
	// Purchase (owner answers 2026-11-30): goods in is the purchase team's AND the godown's, by permission.
	pu := p.Purchase
	purchaseView := []string{pu.Suppliers.Read, pu.Orders.Read, pu.Bills.Read, pu.Payments.Read}
	purchaseFull := []string{
		pu.Suppliers.Read, pu.Suppliers.Manage, pu.Orders.Read, pu.Orders.Manage, pu.Receipts.Manage, pu.Receipts.Direct,
		pu.Bills.Read, pu.Bills.Manage, pu.Bills.AcceptVariance, pu.Payments.Read, pu.Payments.Record,
		pu.Materials.Read, pu.Materials.Manage, pu.JobWork.Read, pu.JobWork.Manage,
	}
	purchaseExec := []string{
		pu.Suppliers.Read, pu.Orders.Read, pu.Orders.Manage, pu.Receipts.Manage,
		pu.Materials.Read, pu.Materials.Manage, pu.JobWork.Read, pu.JobWork.Manage,
	}
	// ADR 0092 grants; TestDefaultRoleCatalog_ReportAndExportGrants lists them per role.
	salesReports := []string{p.Reports.Sales.View, p.Reports.Sales.Export, p.Crm.Leads.Export, p.Orders.Quotations.Export,
		p.Orders.Orders.Export, p.Orders.Payments.Export}
	salesView := []string{p.Reports.Sales.View}
	purchaseReports := []string{p.Reports.Purchase.View, p.Reports.Purchase.Export}
	stockReports := []string{p.Reports.Stock.View, p.Reports.Stock.Export}
	dispatchReports := []string{p.Reports.Dispatch.View, p.Reports.Dispatch.Export}
	crmView := []string{p.Reports.CRM.View}
	crmReports := []string{p.Reports.CRM.View, p.Reports.CRM.Export}
	gstReports := []string{p.Reports.GST.View, p.Reports.GST.Export}
	accountsManagerReports := slices.Concat(gstReports, purchaseReports, []string{p.Reports.Sales.View, p.Reports.Sales.Export,
		p.Orders.Orders.Export, p.Orders.Invoices.Export, p.Orders.Payments.Export, p.Inventory.Stock.Export,
		pu.Suppliers.Export, pu.Bills.Export, pu.Payments.Export, pu.JobWork.Export})
	purchaseManagerExports := slices.Concat(purchaseReports, []string{p.Inventory.Catalog.Export, p.Inventory.Stock.Export,
		pu.Suppliers.Export, pu.Orders.Export, pu.Bills.Export, pu.Payments.Export, pu.Materials.Export, pu.JobWork.Export})
	// PUR-I13: the godown picks the supplier of a receipt; accounts picks the product and batch of a return
	purchaseGodown := []string{pu.Suppliers.Read, pu.Orders.Read, pu.Receipts.Manage, pu.Materials.Read}
	marketplaceRead := []string{p.Marketplace.Leads.Browse, p.Marketplace.Purchases.Read, p.Marketplace.Wallet.Read}
	purchaseAccounts := slices.Concat(invRead, []string{
		pu.Suppliers.Read, pu.Orders.Read, pu.Bills.Read, pu.Bills.Manage, pu.Payments.Read, pu.Payments.Record, pu.JobWork.Read,
	})
	// PUR-I4: releasing a held bill is a manager's step (maker-checker)
	purchaseChecker := []string{pu.Bills.AcceptVariance}
	want := map[string][]string{
		role.SystemRoles.Tenant.Administrator:       []string{p.Meta.TenantAdmin},
		role.SystemRoles.Tenant.OfficeAdministrator: slices.Concat([]string{p.Meta.TenantAdmin}, invRead, tasksTeam, ordersRead),
		role.SystemRoles.Tenant.SeniorManager: slices.Concat(tasksTeam, directory, approver, crmManager, invRead,
			[]string{p.Dispatch.ConsignmentNotes.Read}, ordersRead, ordersTeamScope, targetsSet, discounts, purchaseView, marketplaceRead, salesReports, activityTeam, performanceManager, dispatchReports, crmReports),
		role.SystemRoles.Tenant.OfficeExecutive: tasksMember,
		role.SystemRoles.Tenant.SalesManager:    slices.Concat(tasksTeam, directory, approver, crmManager, invRead, ordersFull, ordersTeamScope, targetsSet, discounts, marketplaceRead, salesReports, []string{p.Orders.Schemes.Manage, p.Orders.PriceLists.Write}, activityTeam, performanceManager, crmReports),
		role.SystemRoles.Tenant.SalesExecutive:  slices.Concat(tasksMember, ordersExec, crmExec, salesView, activityOwn, crmView, []string{p.Inventory.Catalog.Read}),
		role.SystemRoles.Tenant.AccountsManager: slices.Concat(tasksTeam, directory, approver, accountsRead, []string{p.Orders.Orders.Manage},
			[]string{p.Orders.WriteOffs.Manage, p.Orders.WriteOffs.Approve},
			[]string{p.Orders.Credit.Manage, p.Orders.Credit.Override, p.Orders.Cheques.Reconcile}, purchaseAccounts, purchaseChecker, []string{p.Inventory.Stock.Approve, p.Inventory.Stock.Block, p.Inventory.Stock.Unblock}, accountsManagerReports, stockReports),
		role.SystemRoles.Tenant.AccountsExecutive: slices.Concat(tasksMember, accountsRead, []string{p.Orders.WriteOffs.Manage, p.Orders.Cheques.Reconcile},
			purchaseAccounts, salesView, gstReports, purchaseReports),
		// a catalogue manager must be able to read the catalogue (else its product writes answer 204)
		role.SystemRoles.Tenant.PurchaseManager: slices.Concat(
			[]string{p.Inventory.Catalog.Read, p.Inventory.Catalog.Manage, p.Inventory.Stock.Read, p.Inventory.Stock.Manage},
			tasksTeam, directory, approver, purchaseFull, purchaseManagerExports, stockReports),
		role.SystemRoles.Tenant.PurchaseExecutive: slices.Concat(tasksMember, invRead, purchaseExec),
		role.SystemRoles.Tenant.DispatchManager: slices.Concat(tasksTeam, dispatchOps, directory, approver,
			[]string{p.Orders.Orders.Read, p.Orders.Orders.ReadAll, p.Orders.Orders.Pack, p.Inventory.Catalog.Read, p.Inventory.Stock.Read}, purchaseGodown,
			[]string{p.Orders.Orders.Export, p.Inventory.Stock.Export}, stockReports, dispatchReports),
		// the dispatch team packs and ships every order of the company, and books goods in at the godown
		role.SystemRoles.Tenant.DispatchExecutive: slices.Concat(tasksMember, dispatchOps, []string{p.Orders.Orders.Read, p.Orders.Orders.ReadAll, p.Orders.Orders.Pack, p.Inventory.Catalog.Read}, purchaseGodown),
		role.SystemRoles.Tenant.HrManager:         slices.Concat(tasksTeam, directory, approver, []string{p.Users.Update}),
		role.SystemRoles.Tenant.HrExecutive:       slices.Concat(tasksMember, directory),
		role.SystemRoles.Tenant.TeamLead:          slices.Concat(tasksTeam, directory, approver, crmLead, ordersExec, ordersTeamScope, targetsSet, discounts, salesView, activityTeam, []string{p.Reports.Leaderboard.View, p.Inventory.Catalog.Read}, crmView),
	}
	// Every tenant role additionally carries the self-service notification
	// inbox bundle, and every non-owner role may request elevation. The
	// comparison is as a set: order and duplicates carry no meaning.
	notificationsInbox := []string{p.Notifications.Inbox.Read, p.Notifications.Inbox.Manage}
	asSet := func(xs []string) []string {
		out := slices.Clone(xs)
		slices.Sort(out)
		return slices.Compact(out)
	}
	// People (roadmap P-1): every role marks its own day; a task-team role also answers its team.
	pp := p.People
	peopleMember := []string{pp.Attendance.Record, pp.Leave.Apply, pp.Reports.Submit}
	peopleTeam := []string{pp.Attendance.ReadTeam, pp.Attendance.Manage, pp.Leave.ReadTeam, pp.Leave.Approve,
		pp.Reports.ReadTeam, pp.Reports.Review, pp.Reviews.ReadTeam, pp.Reviews.Write}
	hr := role.SystemRoles.Tenant.HrManager
	want[hr] = append(want[hr], pp.Attendance.ReadAll, pp.Attendance.ManageAll, pp.Leave.ReadAll, pp.Leave.ApproveAll,
		pp.Reports.ReadAll, pp.Reviews.ReadAll, pp.Configure, pp.Attendance.Export, pp.Leave.Export, pp.Reports.Export,
		p.Users.Employment.Manage)
	hrExec := role.SystemRoles.Tenant.HrExecutive
	want[hrExec] = append(want[hrExec], pp.Attendance.ReadAll, pp.Leave.ReadAll)
	for name, perms := range want {
		if slices.Contains(perms, p.Tasks.WorkItems.ReadTeam) {
			perms = slices.Concat(perms, peopleTeam)
		}
		want[name] = asSet(slices.Concat(perms, peopleMember, notificationsInbox, elevation))
	}
	for _, s := range specs {
		if s.Name == role.SystemRoles.Tenant.CompanyOwner {
			continue
		}
		if s.IsSystemDefault {
			t.Errorf("non-Owner role %q is system-default — only CompanyOwner should be", s.Name)
		}
		wantPerms, ok := want[s.Name]
		if !ok {
			t.Errorf("role %q has no expected-permission entry — update test if catalog grew", s.Name)
			continue
		}
		if got := asSet(s.Permissions); !slices.Equal(got, wantPerms) {
			t.Errorf("role %q permissions:\n  got  %v\n  want %v", s.Name, got, wantPerms)
		}
	}
}

func TestDefaultRoleCatalog_TierLevels(t *testing.T) {
	t.Parallel()
	r := role.SystemRoles.Tenant
	want := map[string]int{
		r.CompanyOwner: 0, r.Administrator: 10, r.OfficeAdministrator: 10, r.SeniorManager: 15,
		r.SalesManager: 20, r.PurchaseManager: 20, r.DispatchManager: 20, r.HrManager: 20, r.AccountsManager: 20, r.TeamLead: 30,
		r.AccountsExecutive: 50, r.SalesExecutive: 50, r.PurchaseExecutive: 50, r.DispatchExecutive: 50, r.HrExecutive: 50, r.OfficeExecutive: 50,
	}
	specs := seed.DefaultRoleCatalog()
	if len(specs) != len(want) {
		t.Fatalf("catalog has %d roles, want %d", len(specs), len(want))
	}
	for _, s := range specs {
		lvl, ok := want[s.Name]
		if !ok {
			t.Errorf("unexpected role %q", s.Name)
			continue
		}
		if s.HierarchyLevel != lvl {
			t.Errorf("%s level = %d, want %d", s.Name, s.HierarchyLevel, lvl)
		}
	}
}

func TestDefaultRoleCatalog_DailyWorkGrants(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	r := role.SystemRoles.Tenant
	must := map[string][]string{
		r.Administrator:  {p.Meta.TenantAdmin, p.Meta.RequestPermissionElevation},
		r.SalesManager:   {p.Users.View, p.Roles.View, p.Roles.Approve, p.Crm.Leads.ReadTeam, p.Crm.Leads.ReadUnassigned, p.Crm.Leads.Assign, p.Crm.Leads.Manage},
		r.TeamLead:       {p.Users.View, p.Roles.View, p.Roles.Approve, p.Crm.Leads.Read, p.Crm.Leads.Manage, p.Crm.Leads.Assign, p.Tasks.WorkItems.Reassign},
		r.SalesExecutive: {p.Crm.Leads.Read, p.Crm.Leads.Manage, p.Meta.RequestPermissionElevation},
		r.HrManager:      {p.Roles.Approve, p.Users.Update},
	}
	mustNot := map[string][]string{
		r.TeamLead:       {p.Tasks.WorkItems.ReadAll, p.Crm.Leads.ReadAll},
		r.SalesExecutive: {p.Users.View, p.Roles.Approve},
		r.CompanyOwner:   {p.Roles.Approve},
	}
	for _, s := range seed.DefaultRoleCatalog() {
		for _, n := range must[s.Name] {
			if !slices.Contains(s.Permissions, n) {
				t.Errorf("%s missing %s", s.Name, n)
			}
		}
		for _, n := range mustNot[s.Name] {
			if slices.Contains(s.Permissions, n) {
				t.Errorf("%s must not hold %s", s.Name, n)
			}
		}
	}
}

// S-1 (ADR 0076): no seeded role below the Administrator tier holds a company-wide scope key
// except the functional-all grant on orders (dispatch and accounts roles only). tenant.admin
// roles carry the keys through implication, not explicitly.
func TestDefaultRoleCatalog_NoCompanyWideSightBelowAdminTier(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	r := role.SystemRoles.Tenant
	wide := []string{p.Crm.Leads.ReadAll, p.Orders.Quotations.ReadAll, p.Tasks.WorkItems.ReadAll}
	ordersAllHolders := []string{r.DispatchManager, r.DispatchExecutive, r.AccountsManager, r.AccountsExecutive}
	for _, s := range seed.DefaultRoleCatalog() {
		for _, n := range wide {
			if slices.Contains(s.Permissions, n) {
				t.Errorf("%s holds %s; below the Administrator tier scope follows the tree (V4)", s.Name, n)
			}
		}
		holds := slices.Contains(s.Permissions, p.Orders.Orders.ReadAll)
		if holds != slices.Contains(ordersAllHolders, s.Name) {
			t.Errorf("%s holds orders.orders.read_all = %v; only dispatch and accounts roles may (V2)", s.Name, holds)
		}
		for _, n := range []string{p.Crm.Leads.ReadUnassigned} {
			want := s.Name == r.SalesManager || s.Name == r.SeniorManager
			if slices.Contains(s.Permissions, n) != want {
				t.Errorf("%s: %s held = %v, want %v (V5)", s.Name, n, !want, want)
			}
		}
	}
}

// Every non-owner role can ask for elevation (the catalogue godoc says every
// regular user holds it); the owner's tenant.admin already implies it.
func TestDefaultRoleCatalog_EveryNonOwnerCanRequestElevation(t *testing.T) {
	t.Parallel()
	elevation := permission.IdentityPermissions.Meta.RequestPermissionElevation
	for _, s := range seed.DefaultRoleCatalog() {
		held := slices.Contains(s.Permissions, elevation)
		if s.Name == role.SystemRoles.Tenant.CompanyOwner {
			if held {
				t.Errorf("%s carries %s redundantly", s.Name, elevation)
			}
			continue
		}
		if !held {
			t.Errorf("%s missing %s", s.Name, elevation)
		}
	}
}

// Nothing in the seed holds a platform-reserved permission (tenant.admin, which
// defines the Admin tier, is the one reserved name roles carry), and every name is in the catalogue.
func TestDefaultRoleCatalog_OnlyKnownTenantPermissions(t *testing.T) {
	t.Parallel()
	for _, s := range seed.DefaultRoleCatalog() {
		for _, n := range s.Permissions {
			if !permission.IsKnown(n) || (permission.IsPlatformReserved(n) && n != permission.IdentityPermissions.Meta.TenantAdmin) {
				t.Errorf("%s holds %q (unknown or platform-reserved)", s.Name, n)
			}
		}
	}
}

// ----- ApplyDefaultRoles — pure-Go fake repo -------------------------------

func freshTenantID(t *testing.T) tenancy.ID {
	t.Helper()
	return tenancy.ID(ids.NewV7().String())
}

func TestApplyDefaultRoles_FreshTenant_CreatesAllSpecs(t *testing.T) {
	t.Parallel()
	repo := roletest.NewFakeRepository()
	tid := freshTenantID(t)

	roles, err := seed.ApplyDefaultRoles(t.Context(), repo, tid, testNow)
	if err != nil {
		t.Fatalf("ApplyDefaultRoles: %v", err)
	}
	if len(roles) != len(seed.DefaultRoleCatalog()) {
		t.Fatalf("returned roles: got %d want %d",
			len(roles), len(seed.DefaultRoleCatalog()))
	}
	listed, _ := repo.ListByTenant(t.Context(), tid)
	if len(listed) != len(roles) {
		t.Fatalf("repo state: got %d want %d", len(listed), len(roles))
	}
	// CompanyOwner must carry Meta.TenantAdmin + the full Tasks
	// manager bundle (BRD §6.8) after apply.
	for _, r := range roles {
		if r.Name() != role.SystemRoles.Tenant.CompanyOwner {
			continue
		}
		names := make([]string, 0, len(r.Permissions()))
		for _, p := range r.Permissions() {
			names = append(names, p.Name())
		}
		mustInclude := []string{
			permission.IdentityPermissions.Meta.TenantAdmin,
			permission.IdentityPermissions.Tasks.WorkItems.Read,
			permission.IdentityPermissions.Tasks.WorkItems.ReadTeam, // read_all comes through tenant.admin (ADR 0076)
			permission.IdentityPermissions.Tasks.WorkItems.Manage,
			permission.IdentityPermissions.Tasks.WorkItems.Reassign,
		}
		for _, want := range mustInclude {
			if !slices.Contains(names, want) {
				t.Fatalf("CompanyOwner missing %q after apply: got %v", want, names)
			}
		}
		return
	}
	t.Fatal("CompanyOwner not in apply result")
}

func TestApplyDefaultRoles_Idempotent_SecondCallNoOps(t *testing.T) {
	t.Parallel()
	repo := roletest.NewFakeRepository()
	tid := freshTenantID(t)

	first, err := seed.ApplyDefaultRoles(t.Context(), repo, tid, testNow)
	if err != nil {
		t.Fatalf("first apply: %v", err)
	}
	second, err := seed.ApplyDefaultRoles(t.Context(), repo, tid, testNow)
	if err != nil {
		t.Fatalf("second apply (idempotent): %v", err)
	}
	if len(first) != len(second) {
		t.Fatalf("idempotency: first %d second %d", len(first), len(second))
	}
	listed, _ := repo.ListByTenant(t.Context(), tid)
	if len(listed) != len(seed.DefaultRoleCatalog()) {
		t.Fatalf("repo grew on second apply: got %d want %d",
			len(listed), len(seed.DefaultRoleCatalog()))
	}
}

func TestApplyDefaultRoles_RejectsZeroTenantID(t *testing.T) {
	t.Parallel()
	repo := roletest.NewFakeRepository()
	if _, err := seed.ApplyDefaultRoles(t.Context(), repo, tenancy.ID(""), testNow); err == nil {
		t.Fatal("ApplyDefaultRoles with zero tenantID: expected error")
	}
}

func TestDefaultRoleCatalog_ManagersBrowseAndRead(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	r := role.SystemRoles.Tenant
	for _, s := range seed.DefaultRoleCatalog() {
		managers := s.Name == r.SeniorManager || s.Name == r.SalesManager
		for _, n := range []string{p.Marketplace.Leads.Browse, p.Marketplace.Purchases.Read, p.Marketplace.Wallet.Read} {
			if got := slices.Contains(s.Permissions, n); got != managers {
				t.Errorf("%s holds %s = %v, want %v", s.Name, n, got, managers)
			}
		}
		if slices.Contains(s.Permissions, p.Marketplace.Leads.Purchase) {
			t.Errorf("%s must not hold purchase by default", s.Name)
		}
	}
}

// heldBy names the default roles holding the permission.
func heldBy(name string) []string {
	var out []string
	for _, s := range seed.DefaultRoleCatalog() {
		if slices.Contains(s.Permissions, name) {
			out = append(out, s.Name)
		}
	}
	slices.Sort(out)
	return out
}

// W1 registers spec: which default role reads and exports which report, and exports which list. The
// Owner and the administrators hold every one through tenant.admin.
func TestDefaultRoleCatalog_ReportAndExportGrants(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	r := role.SystemRoles.Tenant
	salesViewers := []string{r.SeniorManager, r.SalesManager, r.TeamLead, r.SalesExecutive, r.AccountsManager, r.AccountsExecutive}
	salesChain := []string{r.SeniorManager, r.SalesManager}
	accounts := []string{r.AccountsManager}
	accountsAndPurchase := []string{r.AccountsManager, r.PurchaseManager}
	want := map[string][]string{
		p.Reports.Sales.View:        salesViewers,
		p.Reports.Sales.Export:      {r.SeniorManager, r.SalesManager, r.AccountsManager},
		p.Reports.GST.View:          {r.AccountsManager, r.AccountsExecutive},
		p.Reports.GST.Export:        {r.AccountsManager, r.AccountsExecutive},
		p.Reports.Purchase.View:     {r.AccountsManager, r.AccountsExecutive, r.PurchaseManager},
		p.Reports.Purchase.Export:   {r.AccountsManager, r.AccountsExecutive, r.PurchaseManager},
		p.Reports.Stock.View:        {r.AccountsManager, r.PurchaseManager, r.DispatchManager},
		p.Reports.Stock.Export:      {r.AccountsManager, r.PurchaseManager, r.DispatchManager},
		p.Reports.Dispatch.View:     {r.SeniorManager, r.DispatchManager},
		p.Reports.Dispatch.Export:   {r.SeniorManager, r.DispatchManager},
		p.Reports.CRM.View:          {r.SeniorManager, r.SalesManager, r.TeamLead, r.SalesExecutive},
		p.Reports.CRM.Export:        salesChain,
		p.Crm.Leads.Export:          salesChain,
		p.Orders.Quotations.Export:  salesChain,
		p.Orders.Orders.Export:      {r.SeniorManager, r.SalesManager, r.AccountsManager, r.DispatchManager},
		p.Orders.Payments.Export:    {r.SeniorManager, r.SalesManager, r.AccountsManager},
		p.Orders.Invoices.Export:    accounts,
		p.Inventory.Catalog.Export:  {r.PurchaseManager},
		p.Inventory.Stock.Export:    {r.AccountsManager, r.PurchaseManager, r.DispatchManager},
		p.Purchase.Suppliers.Export: accountsAndPurchase,
		p.Purchase.Orders.Export:    {r.PurchaseManager},
		p.Purchase.Bills.Export:     accountsAndPurchase,
		p.Purchase.Payments.Export:  accountsAndPurchase,
		p.Purchase.Materials.Export: {r.PurchaseManager},
		p.Purchase.JobWork.Export:   accountsAndPurchase,
	}
	for name, roles := range want {
		roles = slices.Clone(roles)
		slices.Sort(roles)
		if got := heldBy(name); !slices.Equal(got, roles) {
			t.Errorf("%s held by %v, want %v", name, got, roles)
		}
	}
}

// GST returns name every customer of the company, so only the accounts roles read them, and each of
// them already sees every order.
func TestDefaultRoleCatalog_GSTReportsOnlyAccountsRoles(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	r := role.SystemRoles.Tenant
	for _, name := range []string{p.Reports.GST.View, p.Reports.GST.Export} {
		got := heldBy(name)
		if !slices.Equal(got, []string{r.AccountsExecutive, r.AccountsManager}) {
			t.Errorf("%s held by %v, want the two accounts roles", name, got)
		}
		for _, holder := range got {
			if !slices.Contains(heldBy(p.Orders.Orders.ReadAll), holder) {
				t.Errorf("%s holds %s without %s", holder, name, p.Orders.Orders.ReadAll)
			}
		}
	}
}

// An executive takes no list out of the company; reports of their own work they may export only
// where the spec says (the accounts executive's GST and purchase returns).
func TestDefaultRoleCatalog_NoExecutiveExportsAList(t *testing.T) {
	t.Parallel()
	for _, s := range seed.DefaultRoleCatalog() {
		if s.HierarchyLevel != role.HierarchyLevelDefault {
			continue
		}
		for _, n := range s.Permissions {
			if strings.HasSuffix(n, ".export") && !strings.HasPrefix(n, "reports.") {
				t.Errorf("%s holds %s", s.Name, n)
			}
		}
	}
}

// Owner ruling 2026-11-21: only the Company Owner and the Administrator tier hold
// identity.users.create (directly or through tenant.admin). Nothing seeded below
// that tier holds it, and no seeded role below it holds any admin-tier-only name.
func TestDefaultRoleCatalog_OnlyTheAdministratorTierHoldsTheAddUsersPermission(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	holders := map[string]bool{}
	for _, spec := range seed.DefaultRoleCatalog() {
		holdsIt := slices.Contains(spec.Permissions, p.Users.Create) || slices.Contains(spec.Permissions, p.Meta.TenantAdmin)
		holders[spec.Name] = holdsIt
		if holdsIt && authority.Rank(spec.HierarchyLevel) > authority.RankAdmin {
			t.Errorf("%s (level %d) holds identity.users.create", spec.Name, spec.HierarchyLevel)
		}
		for _, n := range spec.Permissions {
			if !authority.MayHoldAt(authority.Rank(spec.HierarchyLevel), n) {
				t.Errorf("%s (level %d) holds %s, which is admin-tier-only", spec.Name, spec.HierarchyLevel, n)
			}
		}
	}
	rr := role.SystemRoles.Tenant
	for _, name := range []string{rr.CompanyOwner, rr.Administrator, rr.OfficeAdministrator} {
		if !holders[name] {
			t.Errorf("%s no longer holds identity.users.create", name)
		}
	}
	for _, name := range []string{rr.SeniorManager, rr.SalesManager, rr.PurchaseManager, rr.DispatchManager, rr.HrManager, rr.TeamLead,
		rr.OfficeExecutive, rr.SalesExecutive, rr.PurchaseExecutive, rr.DispatchExecutive, rr.HrExecutive} {
		if holders[name] {
			t.Errorf("%s holds identity.users.create", name)
		}
	}
}

// PUR-I4, PUR-I13: the godown books goods in against an order and reads no money, only a manager releases a held
// bill, and accounts reads stock to pick the batch of a return.
func TestDefaultRoleCatalog_PurchaseSeparationOfDuties(t *testing.T) {
	t.Parallel()
	pu, stock := permission.IdentityPermissions.Purchase, permission.IdentityPermissions.Inventory.Stock.Read
	names := role.SystemRoles.Tenant
	for name, c := range map[string]struct{ holds, lacks []string }{
		names.DispatchExecutive: {[]string{pu.Suppliers.Read, pu.Receipts.Manage}, []string{pu.Receipts.Direct, pu.Bills.Read, pu.Payments.Read}},
		names.PurchaseExecutive: {[]string{pu.Orders.Manage}, []string{pu.Bills.Read, pu.Payments.Read, pu.Bills.AcceptVariance}},
		names.AccountsExecutive: {[]string{pu.Bills.Manage, stock}, []string{pu.Bills.AcceptVariance}},
		names.AccountsManager:   {[]string{pu.Bills.AcceptVariance}, nil},
		names.PurchaseManager:   {[]string{pu.Bills.AcceptVariance, pu.Receipts.Direct}, nil},
	} {
		at := slices.IndexFunc(seed.DefaultRoleCatalog(), func(s seed.RoleSpec) bool { return s.Name == name })
		if at < 0 {
			t.Fatalf("catalog missing %q", name)
		}
		got := seed.DefaultRoleCatalog()[at].Permissions
		for _, p := range c.holds {
			if !slices.Contains(got, p) {
				t.Errorf("%s lacks %s", name, p)
			}
		}
		for _, p := range c.lacks {
			if slices.Contains(got, p) {
				t.Errorf("%s holds %s", name, p)
			}
		}
	}
}

var updateRoleCatalog = flag.Bool("update-role-catalog", false, "rewrite api/role-catalog.json")

// api/role-catalog.json is the seeded roles and the permission sets the front-end
// reads instead of copying them. Every value comes from the Go rules themselves.
func TestRoleCatalogJSON_IsFresh(t *testing.T) {
	t.Parallel()
	const path = "../../../../api/role-catalog.json"
	got := roleCatalogJSON(t)
	if *updateRoleCatalog {
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("api/role-catalog.json is stale: go test ./internal/identity/app/seed -run RoleCatalogJSON -update-role-catalog")
	}
}

func roleCatalogJSON(t *testing.T) []byte {
	t.Helper()
	type seededRole struct {
		Name            string `json:"name"`
		HierarchyLevel  int    `json:"hierarchy_level"`
		IsSystemDefault bool   `json:"is_system_default"`
		// Permissions is the grant set; EffectivePermissions is what a member holding
		// only this role satisfies in their own company.
		Permissions          []string `json:"permissions"`
		EffectivePermissions []string `json:"effective_permissions"`
	}
	doc := struct {
		Roles                []seededRole        `json:"roles"`
		Permissions          []string            `json:"permissions"`
		PlatformReserved     []string            `json:"platform_reserved"`
		PlatformEquivalents  map[string][]string `json:"platform_equivalents"`
		PlatformManagedRole  []string            `json:"platform_managed_role"`
		ImpliedByTenantAdmin []string            `json:"implied_by_tenant_admin"`
		AdminTierOnly        []string            `json:"admin_tier_only"`
		AdminTierRank        int                 `json:"admin_tier_rank"`
		// Decisions are claims and what authn allows them, for the front-end's tests.
		Decisions []decision `json:"decisions"`
	}{PlatformEquivalents: map[string][]string{}, AdminTierRank: permission.AdminTierRank}
	sorted := func(names []string) []string {
		out := slices.Clone(names)
		slices.Sort(out)
		return slices.Compact(out)
	}
	for _, p := range permission.All() {
		name := p.Name()
		doc.Permissions = append(doc.Permissions, name)
		if permission.IsPlatformReserved(name) {
			doc.PlatformReserved = append(doc.PlatformReserved, name)
		}
		if eq := permission.PlatformEquivalents(name); eq != nil {
			doc.PlatformEquivalents[name] = sorted(eq)
		}
		if permission.IsPlatformManagedRole(name) {
			doc.PlatformManagedRole = append(doc.PlatformManagedRole, name)
		}
		if permission.ImpliedByTenantAdmin(name) {
			doc.ImpliedByTenantAdmin = append(doc.ImpliedByTenantAdmin, name)
		}
	}
	doc.Permissions = sorted(doc.Permissions)
	doc.PlatformReserved = sorted(doc.PlatformReserved)
	doc.PlatformManagedRole = sorted(doc.PlatformManagedRole)
	doc.ImpliedByTenantAdmin = sorted(doc.ImpliedByTenantAdmin)
	doc.AdminTierOnly = sorted(permission.AdminTierOnlyPermissions())
	for _, spec := range seed.DefaultRoleCatalog() {
		grants := sorted(spec.Permissions)
		rank := spec.HierarchyLevel
		doc.Roles = append(doc.Roles, seededRole{
			Name: spec.Name, HierarchyLevel: spec.HierarchyLevel, IsSystemDefault: spec.IsSystemDefault,
			Permissions: grants,
			EffectivePermissions: authn.EffectivePermissions(&tokenclaims.Claims{
				TenantID: "0190a000-0000-7000-8000-000000000001", TenantSlug: "acme",
				IsSuperUser: spec.IsSuperAdmin, Permissions: grants, Rank: &rank,
			}),
		})
	}
	doc.Decisions = decisions()
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(out, '\n')
}

type decision struct {
	Name          string   `json:"name"`
	TenantSlug    string   `json:"tenant_slug"`
	IsPlatform    bool     `json:"is_platform"`
	IsSuperUser   bool     `json:"is_super_user"`
	Impersonation bool     `json:"impersonation"`
	Grants        []string `json:"permission"`
	Rank          int      `json:"rank"`
	Effective     []string `json:"effective_permissions"`
}

// decisions are the callers whose rules differ from "holds what was granted".
func decisions() []decision {
	p := permission.IdentityPermissions
	var equivalents []string
	for _, perm := range permission.All() {
		equivalents = append(equivalents, permission.PlatformEquivalents(perm.Name())...)
	}
	slices.Sort(equivalents)
	platform := authn.PlatformTenantSlug
	out := []decision{
		{Name: "company_super_user", TenantSlug: "acme", IsSuperUser: true},
		{Name: "company_tenant_admin", TenantSlug: "acme", Grants: []string{p.Meta.TenantAdmin}, Rank: permission.AdminTierRank},
		{Name: "impersonation_session", TenantSlug: "acme", Impersonation: true, Grants: []string{p.Meta.TenantAdmin}, Rank: permission.AdminTierRank},
		{Name: "platform_super_user", TenantSlug: platform, IsPlatform: true, IsSuperUser: true},
		{Name: "platform_operator_platform_grant", TenantSlug: platform, IsPlatform: true, Grants: slices.Compact(equivalents), Rank: permission.AdminTierRank},
		{Name: "stale_admin_only_grant", TenantSlug: "acme", Grants: []string{p.Users.Create}, Rank: permission.AdminTierRank + 1},
	}
	for i, d := range out {
		claims := &tokenclaims.Claims{
			TenantID: "0190a000-0000-7000-8000-000000000001", TenantSlug: d.TenantSlug,
			IsPlatform: d.IsPlatform, IsSuperUser: d.IsSuperUser, Permissions: d.Grants, Rank: &out[i].Rank,
		}
		if d.Impersonation {
			claims.Act = &tokenclaims.ActClaim{Sub: "0190a000-0000-7000-8000-000000000002"}
		}
		out[i].Effective = authn.EffectivePermissions(claims)
		if d.Grants == nil {
			out[i].Grants = []string{}
		}
	}
	return out
}

// The committed file carries claims-to-allowed vectors, so a change to the super-user,
// operator or platform-managed rule reaches the front-end's tests.
func TestRoleCatalogJSON_PublishesDecisionVectors(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../../api/role-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Decisions []struct {
			Name      string   `json:"name"`
			Effective []string `json:"effective_permissions"`
		} `json:"decisions"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	rolesManage := permission.IdentityPermissions.Roles.Manage
	usersCreate := permission.IdentityPermissions.Users.Create
	want := map[string]map[string]bool{
		"company_super_user":               {usersCreate: true, rolesManage: false},
		"company_tenant_admin":             {usersCreate: true, rolesManage: false},
		"impersonation_session":            {usersCreate: true, rolesManage: true},
		"platform_super_user":              {usersCreate: true, rolesManage: true},
		"platform_operator_platform_grant": {rolesManage: true},
		"stale_admin_only_grant":           {usersCreate: false},
	}
	for _, d := range doc.Decisions {
		for name, allowed := range want[d.Name] {
			if slices.Contains(d.Effective, name) != allowed {
				t.Errorf("%s: %s allowed = %v, want %v", d.Name, name, !allowed, allowed)
			}
		}
		delete(want, d.Name)
	}
	if len(want) > 0 {
		t.Errorf("missing decision vectors: %v", slices.Sorted(maps.Keys(want)))
	}
}
