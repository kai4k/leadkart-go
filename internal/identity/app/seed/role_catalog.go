// Package seed defines the canonical Identity-tier seed data + the
// idempotent Apply functions tenant-onboarding (and admin tooling)
// use to project that data onto a fresh tenant.
//
// `DefaultRoleCatalog` mirrors the .NET parent's
// Application.Tenants.Services.DefaultRoleCatalog: a fixed list of
// (Name, IsSystemDefault, HierarchyLevel, Permissions) tuples. The
// list is deliberately small in v0.2 — most tenant roles ship as
// empty placeholders for product UX to populate later. Only
// CompanyOwner carries a permission grant (Meta.TenantAdmin) so the
// first user a tenant admin onboards has full operational authority.
package seed

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// RoleSpec is the wire-stable shape of one entry in
// [DefaultRoleCatalog]. Materialised into a [role.Role] aggregate at
// seed-apply time via [role.New] + per-permission [role.Role.GrantPermission].
//
// Name is the user-facing display string (matches admin UI labels +
// integration-event payloads). HierarchyLevel uses the same lower-=-higher
// authority semantics as `role.HierarchyLevel*` constants.
type RoleSpec struct {
	Name            string
	IsSystemDefault bool
	IsSuperAdmin    bool
	HierarchyLevel  int
	Permissions     []string
}

// DefaultRoleCatalog returns the canonical default Tenant-tier roles
// every fresh tenant receives at onboarding. Mirror of the .NET
// parent's `DefaultRoleCatalog.Roles` — keep names + hierarchy-levels
// in lockstep.
//
// Returns a fresh slice on each call (callers may mutate without
// worrying about poisoning a shared package var).
//
// Rank ladder (ADR 0069 H1; BRD §6.7): Owner 0, Administrator and Office
// Administrator 10, Senior Manager 15, the department managers 20, Team Lead
// 30, every executive 50. Lower = more senior; a role only ever acts on roles
// below it.
//
// Grant policy (ADR 0069 H5; BRD §3.2 and §6.7):
//
//   - CompanyOwner         → tenant.admin + the Tasks, Dispatch and Orders bundles
//   - Administrator, OfficeAdministrator → tenant.admin (new tenants; existing
//     tenants opt in, ADR 0069 Q2) + the Tasks manager bundle; OfficeAdministrator
//     also reads inventory and orders
//   - managers (Senior, Sales, Purchase, Dispatch, HR) and Team Lead → the
//     directory views (users.view, roles.view) and roles.approve, so a manager
//     can see the people and roles they approve for; plus their daily work:
//     Senior and Sales managers get the full CRM lead set, Purchase the
//     inventory write set (ADR 0061 amendment 1), Dispatch the consignment and
//     order-read set, HR the directory and approval set plus identity.users.update
//     (reporting lines, rank-gated by the authority policy), Team Lead
//     crm.leads.{read,manage} and the tasks it hands out
//   - Sales Executive      → crm.leads.{read,manage} on top of quotes and orders
//   - every non-owner role → identity.meta.request_permission_elevation
//   - ADR 0076: no role below the Administrator tier holds crm.leads.read_all,
//     orders.quotations.read_all or tasks.work_items.read_all. Managers and Team
//     Lead hold the read_team tier (their reporting subtree); Senior and Sales
//     managers also hold crm.leads.read_unassigned. orders.orders.read_all is
//     functional: only the dispatch and accounts roles hold it. The Accounts
//     Manager and Accounts Executive roles are new. The full grant table is in
//     ADR 0076 section 3.
//
// Returns a fresh slice on each call (callers may mutate without
// worrying about poisoning a shared package var).
func DefaultRoleCatalog() []RoleSpec {
	p := permission.IdentityPermissions

	// Tasks permission policy per BRD §6.8 + §6.7 visibility:
	//   - Every tenant role gets Read + Manage (own tasks — create + complete
	//     + cancel — is a baseline workflow capability).
	//   - Manager-tier roles (SalesManager / PurchaseManager / DispatchManager /
	//     HrManager) + OfficeAdministrator + CompanyOwner additionally get
	//     ReadAll + Reassign (team-wide visibility + hierarchy-gated
	//     reassignment per §6.7 visibility rule).
	//   - Administrator / SeniorManager are above the operational tier and
	//     inherit the same manager-grade Tasks bundle.
	tasksMember := []string{p.Tasks.WorkItems.Read, p.Tasks.WorkItems.Manage}
	// ADR 0076: managers hold the TEAM tier (their subtree), never read_all; the
	// Administrator tier gets the company through tenant.admin.
	tasksTeam := []string{
		p.Tasks.WorkItems.Read, p.Tasks.WorkItems.ReadTeam,
		p.Tasks.WorkItems.Manage, p.Tasks.WorkItems.Reassign,
	}

	// People (roadmap P-1): every member marks their own day, applies for leave and writes their
	// report; whoever leads a task team also sees and answers that team; HR runs the company's.
	// _all and manage/approve_all are HR Manager's (and tenant.admin's); no rank-and-file role
	// holds an export.
	peopleMember := []string{p.People.Attendance.Record, p.People.Leave.Apply, p.People.Reports.Submit}
	peopleTeam := []string{
		p.People.Attendance.ReadTeam, p.People.Attendance.Manage, p.People.Leave.ReadTeam, p.People.Leave.Approve,
		p.People.Reports.ReadTeam, p.People.Reports.Review, p.People.Reviews.ReadTeam, p.People.Reviews.Write,
	}
	peopleHRManager := []string{
		p.People.Attendance.ReadAll, p.People.Attendance.ManageAll, p.People.Leave.ReadAll, p.People.Leave.ApproveAll,
		p.People.Reports.ReadAll, p.People.Reviews.ReadAll, p.People.Configure,
		p.People.Attendance.Export, p.People.Leave.Export, p.People.Reports.Export, p.Users.Employment.Manage,
	}
	peopleHRExecutive := []string{p.People.Attendance.ReadAll, p.People.Leave.ReadAll}

	// Dispatch permission policy per BRD §6.6: the Dispatch roles own the
	// ConsignmentNote workflow (create slots + drive carrier status). Read
	// + Manage both go to DispatchManager + DispatchExecutive; CompanyOwner
	// carries the bundle for tenant-wide oversight.
	dispatchOps := []string{p.Dispatch.ConsignmentNotes.Read, p.Dispatch.ConsignmentNotes.Manage}

	// Marketplace (owner 2026-12-17): managers browse leads for sale, read their purchases and the
	// allowance; buying stays with tenant.admin or a grant the owner gives.
	marketplaceRead := []string{p.Marketplace.Leads.Browse, p.Marketplace.Purchases.Read, p.Marketplace.Wallet.Read}

	// Orders permission policy per BRD §6.4: sales roles own the quote→order
	// flow. ordersFull (managers + owner) drives the full lifecycle; ordersExec
	// (sales executives) can quote + record payments + view; ordersRead
	// (office back-office) is view-only.
	ordersFull := []string{
		p.Orders.Quotations.Read, p.Orders.Quotations.Manage,
		p.Orders.Orders.Read, p.Orders.Orders.Manage,
		p.Orders.Payments.Read, p.Orders.Payments.Record,
		p.Orders.Invoices.Read,
	}
	ordersExec := []string{
		p.Orders.Quotations.Read, p.Orders.Quotations.Manage,
		p.Orders.Orders.Read,
		p.Orders.Payments.Read, p.Orders.Payments.Record,
		p.Orders.Invoices.Read,
	}
	ordersRead := []string{
		p.Orders.Quotations.Read, p.Orders.Orders.Read,
		p.Orders.Payments.Read, p.Orders.Invoices.Read,
	}
	// Which orders and quotations a role SEES is its permissions, never its name (ADR 0075/0076).
	// No scope permission = the records on the caller's own leads (Sales Executive). read_team =
	// plus everyone under the caller in the reporting tree (Team Lead, Sales and Senior Manager).
	// read_all on orders is functional (dispatch and accounts, V2). Owner and the administrators
	// carry tenant.admin, which implies every scope key.
	ordersTeamScope := []string{p.Orders.Quotations.ReadTeam, p.Orders.Orders.ReadTeam}
	// Team Lead, Sales Manager and Senior Manager set the monthly sales targets of the members
	// under them (never their own); Owner and the administrators hold it through tenant.admin.
	targetsSet := []string{p.Orders.Targets.Manage, p.Analytics.ActivityTargets.Manage}
	// every rep reads their own activity; whoever leads a team also reads the team's
	activityOwn := []string{p.Reports.Performance.View}
	activityTeam := []string{p.Reports.Performance.View, p.Reports.Performance.ViewTeam}
	// managers see the leaderboard with names, take the activity reports out and read what bought leads returned
	reportsPerformanceManager := []string{
		p.Reports.Performance.Export, p.Reports.Leaderboard.View, p.Reports.Marketplace.View, p.Reports.Marketplace.Export,
	}
	// accountsRead: the accounts function sees every order, payment and invoice (V2).
	accountsRead := []string{
		p.Orders.Orders.Read, p.Orders.Orders.ReadAll,
		p.Orders.Payments.Read, p.Orders.Payments.Record, p.Orders.Invoices.Read,
	}

	// Receivables (backlog): the accounts function moves due dates and reconciles cheques; the
	// Accounts Executive reconciles but does not move terms. The owner holds both.
	accountsCredit := []string{p.Orders.Credit.Manage, p.Orders.Credit.Override, p.Orders.Cheques.Reconcile}
	accountsReconcile := []string{p.Orders.Cheques.Reconcile}

	// Notifications inbox is self-service: every tenant role can read +
	// manage its OWN notifications (recipient scoping is enforced in the
	// query, not by role). Folded into every spec below via the post-loop.
	notificationsInbox := []string{p.Notifications.Inbox.Read, p.Notifications.Inbox.Manage}

	// Rank-tier and daily-work bundles (ADR 0069 H1/H5; BRD §3.2, §6.7).
	elevation := []string{p.Meta.RequestPermissionElevation}
	directory := []string{p.Users.View, p.Roles.View}
	approver := []string{p.Roles.Approve}
	crmExec := []string{p.Crm.Leads.Read, p.Crm.Leads.Manage}
	// the Team Lead sees its team's leads and reassigns them (ADR 0075, 0076 L5)
	crmLead := slices.Concat(crmExec, []string{p.Crm.Leads.ReadTeam, p.Crm.Leads.Assign})
	// managers also distribute the unassigned pool (V5); none holds read_all (V4)
	crmManager := slices.Concat(crmLead, []string{p.Crm.Leads.ReadUnassigned})
	invRead := []string{p.Inventory.Catalog.Read, p.Inventory.Stock.Read}
	// Discount and write-off approvals (orders.approval_requests): the sales chain above a rep decides
	// discounts within its own limit; the accounts function posts write-offs, its manager decides
	// them. The Administrator tier gets both through tenant.admin. The same sales chain may type a
	// line's rate where the company allows it (pricing.rate_override); the discount it makes still
	// counts against their limit.
	discountApprover := []string{p.Orders.Discounts.Approve, p.Orders.Quotations.OverrideRate}
	writeOffPoster := []string{p.Orders.WriteOffs.Manage}
	writeOffApprover := []string{p.Orders.WriteOffs.Manage, p.Orders.WriteOffs.Approve}

	// Purchase (purchase-design.md, owner answers 2026-11-30). Goods in belongs to the purchase team
	// AND the godown (dispatch), by permission, not by role name. There is no PO approval flow.
	purchaseView := []string{p.Purchase.Suppliers.Read, p.Purchase.Orders.Read, p.Purchase.Bills.Read, p.Purchase.Payments.Read}
	purchaseFull := []string{
		p.Purchase.Suppliers.Read, p.Purchase.Suppliers.Manage, p.Purchase.Orders.Read, p.Purchase.Orders.Manage,
		p.Purchase.Receipts.Manage, p.Purchase.Receipts.Direct,
		p.Purchase.Bills.Read, p.Purchase.Bills.Manage, p.Purchase.Bills.AcceptVariance, p.Purchase.Payments.Read, p.Purchase.Payments.Record,
		p.Purchase.Materials.Read, p.Purchase.Materials.Manage, p.Purchase.JobWork.Read, p.Purchase.JobWork.Manage,
	}
	purchaseExec := []string{
		p.Purchase.Suppliers.Read, p.Purchase.Orders.Read, p.Purchase.Orders.Manage, p.Purchase.Receipts.Manage,
		p.Purchase.Materials.Read, p.Purchase.Materials.Manage, p.Purchase.JobWork.Read, p.Purchase.JobWork.Manage,
	}
	// the godown books goods in against an order, sees what is on order and picks the supplier on the
	// receipt (suppliers.read shows no money: the balance needs a bills or payments read)
	purchaseGodown := []string{p.Purchase.Suppliers.Read, p.Purchase.Orders.Read, p.Purchase.Receipts.Manage, p.Purchase.Materials.Read}
	// accounts books the supplier's bill, pays it, issues returns and files the job-work return; a return
	// names the product and the batch, so accounts reads the catalogue and the stock
	purchaseAccounts := slices.Concat(invRead, []string{
		p.Purchase.Suppliers.Read, p.Purchase.Orders.Read, p.Purchase.Bills.Read, p.Purchase.Bills.Manage,
		p.Purchase.Payments.Read, p.Purchase.Payments.Record, p.Purchase.JobWork.Read,
	})
	// the checker of a held bill (maker-checker: never the bill's own maker, refused by the command)
	purchaseChecker := []string{p.Purchase.Bills.AcceptVariance}

	// Reports and list export (ADR 0092). Taking records out of the company is its own grant, held by
	// managers; the Administrator tier gets all of it through tenant.admin. GST returns name every
	// customer, so only the accounts roles (which see every order) read them.
	reportsSalesView := []string{p.Reports.Sales.View}
	reportsSalesFull := []string{p.Reports.Sales.View, p.Reports.Sales.Export}
	reportsGSTFull := []string{p.Reports.GST.View, p.Reports.GST.Export}
	reportsPurchaseFull := []string{p.Reports.Purchase.View, p.Reports.Purchase.Export}
	reportsStockFull := []string{p.Reports.Stock.View, p.Reports.Stock.Export}
	reportsDispatchFull := []string{p.Reports.Dispatch.View, p.Reports.Dispatch.Export}
	reportsCRMView := []string{p.Reports.CRM.View}
	reportsCRMFull := []string{p.Reports.CRM.View, p.Reports.CRM.Export}
	exportsSalesChain := []string{p.Crm.Leads.Export, p.Orders.Quotations.Export, p.Orders.Orders.Export, p.Orders.Payments.Export}
	exportsAccounts := []string{
		p.Orders.Orders.Export, p.Orders.Invoices.Export, p.Orders.Payments.Export, p.Inventory.Stock.Export,
		p.Purchase.Suppliers.Export, p.Purchase.Bills.Export, p.Purchase.Payments.Export, p.Purchase.JobWork.Export,
	}
	exportsPurchase := []string{
		p.Inventory.Catalog.Export, p.Inventory.Stock.Export, p.Purchase.Suppliers.Export, p.Purchase.Orders.Export,
		p.Purchase.Bills.Export, p.Purchase.Payments.Export, p.Purchase.Materials.Export, p.Purchase.JobWork.Export,
	}
	exportsDispatch := []string{p.Orders.Orders.Export, p.Inventory.Stock.Export}

	specs := []RoleSpec{
		{
			Name:            role.SystemRoles.Tenant.CompanyOwner,
			IsSystemDefault: true,
			HierarchyLevel:  role.HierarchyLevelOwner,
			Permissions:     slices.Concat([]string{p.Meta.TenantAdmin}, tasksTeam, dispatchOps, ordersFull, accountsCredit),
		},
		{
			Name:           role.SystemRoles.Tenant.Administrator,
			HierarchyLevel: role.HierarchyLevelAdmin,
			Permissions:    []string{p.Meta.TenantAdmin},
		},
		{
			Name:           role.SystemRoles.Tenant.OfficeAdministrator,
			HierarchyLevel: role.HierarchyLevelAdmin,
			Permissions:    slices.Concat([]string{p.Meta.TenantAdmin}, invRead, tasksTeam, ordersRead),
		},
		{
			Name:           role.SystemRoles.Tenant.SeniorManager,
			HierarchyLevel: role.HierarchyLevelSeniorManager,
			Permissions: slices.Concat(tasksTeam, directory, approver, crmManager, invRead,
				[]string{p.Dispatch.ConsignmentNotes.Read}, ordersRead, ordersTeamScope, targetsSet, discountApprover, purchaseView, marketplaceRead,
				reportsSalesFull, exportsSalesChain, activityTeam, reportsPerformanceManager, reportsDispatchFull, reportsCRMFull),
		},
		{
			Name:           role.SystemRoles.Tenant.SalesManager,
			HierarchyLevel: role.HierarchyLevelManager,
			Permissions: slices.Concat(tasksTeam, directory, approver, crmManager, invRead, ordersFull, ordersTeamScope, targetsSet, discountApprover, marketplaceRead,
				reportsSalesFull, exportsSalesChain, []string{p.Orders.Schemes.Manage}, activityTeam, reportsPerformanceManager, reportsCRMFull),
		},
		{
			Name:           role.SystemRoles.Tenant.AccountsManager,
			HierarchyLevel: role.HierarchyLevelManager,
			Permissions: slices.Concat(tasksTeam, directory, approver, accountsRead, []string{p.Orders.Orders.Manage}, writeOffApprover, accountsCredit,
				purchaseAccounts, purchaseChecker, []string{p.Inventory.Stock.Approve, p.Inventory.Stock.Block, p.Inventory.Stock.Unblock}, reportsSalesFull, reportsGSTFull, reportsPurchaseFull, exportsAccounts, reportsStockFull),
		},
		{
			Name:           role.SystemRoles.Tenant.PurchaseManager,
			HierarchyLevel: role.HierarchyLevelManager,
			// a catalogue manager must be able to read the catalogue and the stock it
			// writes, else its writes answer 204 (ADR 0074)
			Permissions: slices.Concat(
				[]string{p.Inventory.Catalog.Read, p.Inventory.Catalog.Manage, p.Inventory.Stock.Read, p.Inventory.Stock.Manage},
				tasksTeam, directory, approver, purchaseFull, reportsPurchaseFull, exportsPurchase, reportsStockFull),
		},
		{
			Name:           role.SystemRoles.Tenant.DispatchManager,
			HierarchyLevel: role.HierarchyLevelManager,
			Permissions: slices.Concat(tasksTeam, dispatchOps, directory, approver,
				[]string{p.Orders.Orders.Read, p.Orders.Orders.ReadAll, p.Inventory.Stock.Read}, purchaseGodown, exportsDispatch, reportsStockFull, reportsDispatchFull),
		},
		{
			Name:           role.SystemRoles.Tenant.HrManager,
			HierarchyLevel: role.HierarchyLevelManager,
			// identity.users.update (reporting lines) gates PUT/DELETE /users/{id}/manager.
			// Those commands decide through the authority policy (ADR 0069): an HR
			// Manager can link or unlink only members it outranks, and cannot appoint
			// itself over a peer or senior or take a report from an equal-rank manager.
			Permissions: slices.Concat(tasksTeam, directory, approver, []string{p.Users.Update}, peopleHRManager),
		},
		{
			// a team lead also sells, and manages at least what its reports can (ADR 0076 section 3.2)
			Name:           role.SystemRoles.Tenant.TeamLead,
			HierarchyLevel: role.HierarchyLevelTeamLead,
			Permissions:    slices.Concat(tasksTeam, directory, approver, crmLead, ordersExec, ordersTeamScope, targetsSet, discountApprover, reportsSalesView, activityTeam, []string{p.Reports.Leaderboard.View}, reportsCRMView),
		},
		{
			Name:           role.SystemRoles.Tenant.OfficeExecutive,
			HierarchyLevel: role.HierarchyLevelDefault,
			Permissions:    tasksMember,
		},
		{
			Name:           role.SystemRoles.Tenant.SalesExecutive,
			HierarchyLevel: role.HierarchyLevelDefault,
			Permissions:    slices.Concat(tasksMember, ordersExec, crmExec, reportsSalesView, activityOwn, reportsCRMView),
		},
		{
			Name:           role.SystemRoles.Tenant.PurchaseExecutive,
			HierarchyLevel: role.HierarchyLevelDefault,
			Permissions:    slices.Concat(tasksMember, invRead, purchaseExec),
		},
		{
			Name:           role.SystemRoles.Tenant.AccountsExecutive,
			HierarchyLevel: role.HierarchyLevelDefault,
			Permissions: slices.Concat(tasksMember, accountsRead, writeOffPoster, accountsReconcile, purchaseAccounts,
				reportsSalesView, reportsGSTFull, reportsPurchaseFull),
		},
		{
			Name:           role.SystemRoles.Tenant.DispatchExecutive,
			HierarchyLevel: role.HierarchyLevelDefault,
			// the dispatch team packs and ships every order of the company
			Permissions: slices.Concat(tasksMember, dispatchOps, []string{p.Orders.Orders.Read, p.Orders.Orders.ReadAll}, purchaseGodown),
		},
		{
			Name:           role.SystemRoles.Tenant.HrExecutive,
			HierarchyLevel: role.HierarchyLevelDefault,
			Permissions:    slices.Concat(tasksMember, directory, peopleHRExecutive),
		},
	}

	// Every tenant role gets the self-service notification inbox. Every role
	// except the owner may also request a permission elevation (the
	// permission catalogue says every regular user holds it); the owner's
	// tenant.admin already implies it.
	for i := range specs {
		specs[i].Permissions = slices.Concat(specs[i].Permissions, notificationsInbox, peopleMember)
		if slices.Contains(specs[i].Permissions, p.Tasks.WorkItems.ReadTeam) {
			specs[i].Permissions = slices.Concat(specs[i].Permissions, peopleTeam)
		}
		if specs[i].Name != role.SystemRoles.Tenant.CompanyOwner {
			specs[i].Permissions = slices.Concat(specs[i].Permissions, elevation)
		}
	}
	return specs
}

// ApplyDefaultRoles materialises the [DefaultRoleCatalog] entries for
// the supplied tenantID. Idempotent — re-running against an already-
// seeded tenant skips existing roles (one ListByTenant read)
// without error. Returns the list of Role aggregates created OR
// already present, in catalog order.
//
// Caller is responsible for the surrounding tenant-context: the
// repo's Add path runs under TxScopeTenant so ctx MUST carry
// tenancy.WithID(tenantID) before invocation. Tenant onboarding
// (Task 20) calls this from inside its single-tx orchestrator under
// platform context — RoleRepository's per-call WithinTx opens its
// own nested-style tx but the GUC carry forward keeps writes routed
// to the right tenant via INSERT WITH CHECK.
//
// CompanyOwner's Meta.TenantAdmin permission is granted via
// role.NewWithPermissions BEFORE Add — emits PermissionGrantedEvent
// alongside the CreatedEvent on the same drain.
func ApplyDefaultRoles(
	ctx context.Context,
	repo role.Repository,
	tenantID tenancy.ID,
	now time.Time,
) ([]*role.Role, error) {
	if tenantID.IsZero() {
		return nil, errors.New("seed: tenantID required")
	}
	specs := DefaultRoleCatalog()
	// One read of the tenant's roles, not one lookup per spec: the holder of a name is its active
	// role, else the newest inactive one (the GetByTenantAndName rule).
	seeded, err := repo.ListByTenant(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("seed: list roles: %w", err)
	}
	holders := make(map[string]*role.Role, len(seeded))
	for _, r := range seeded {
		cur, ok := holders[r.Name()]
		if !ok || (!cur.IsActive() && (r.IsActive() || r.CreatedAt().After(cur.CreatedAt()))) {
			holders[r.Name()] = r
		}
	}
	out := make([]*role.Role, 0, len(specs))
	for _, spec := range specs {
		if existing, ok := holders[spec.Name]; ok {
			// Already seeded — skip without error (idempotency).
			out = append(out, existing)
			continue
		}

		perms := make([]*permission.Permission, 0, len(spec.Permissions))
		for _, pname := range spec.Permissions {
			p, perr := permission.TryFromConstant(pname)
			if perr != nil {
				return nil, fmt.Errorf("seed: unknown permission %q in spec %q: %w",
					pname, spec.Name, perr)
			}
			perms = append(perms, p)
		}
		// A system-default role's permission set is fixed at construction.
		r, err := role.NewWithPermissions(
			role.ID(ids.NewV7().String()),
			tenantID,
			spec.Name,
			spec.IsSystemDefault,
			spec.HierarchyLevel,
			spec.IsSuperAdmin,
			perms,
			now,
		)
		if err != nil {
			return nil, fmt.Errorf("seed: build role %q: %w", spec.Name, err)
		}
		if err := repo.Add(ctx, r); err != nil {
			return nil, fmt.Errorf("seed: add role %q: %w", spec.Name, err)
		}
		out = append(out, r)
	}
	return out, nil
}
