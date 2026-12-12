// targets_bridge.go — the composition-root adapters of the sales targets (Orders): the people
// of the tree are Identity's data and the product names Inventory's, and a module may not read
// another module's schema, so the two reads live here, like the lead-scope bridge.
package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
)

// targetPeople answers targetplan.MemberLister: the members and their rank from
// identity.tenant_memberships, who sells from Identity's role holders and CRM's lead owners.
type targetPeople struct {
	tx      *pg.Transactor
	holders *identityadapters.PermissionHolderReader
	owners  *crmadapters.LeadOwners
}

var _ targetplan.MemberLister = targetPeople{}

func newTargetPeople(pool *pgxpool.Pool, tx *pg.Transactor) targetPeople {
	return targetPeople{tx: tx, holders: identityadapters.NewPermissionHolderReader(pool, tx), owners: crmadapters.NewLeadOwners(pool, tx)}
}

// targetPeopleSQL reads the members with their rank, the ADR 0069 rule identity applies
// (authority.RankOf): the lowest level among the member's live roles, 99 with none, and a level-0
// role that is not the Company Owner system role ($4 names it) counted at the user tier (50), the
// same expression the approver queue's rank floor uses (permission_requests.sql).
const targetPeopleSQL = `
SELECT m.id, m.person_id, p.first_name, p.last_name, m.status, m.reports_to,
       COALESCE((
           SELECT min(CASE WHEN r.hierarchy_level = 0
                            AND NOT (r.is_system_default AND NOT r.is_super_admin AND r.name = $4)
                           THEN 50 ELSE r.hierarchy_level END)
           FROM   identity.role_assignments ra
           JOIN   identity.roles r ON r.id = ra.role_id AND r.tenant_id = ra.tenant_id
           WHERE  ra.membership_id = m.id
             AND  ra.tenant_id     = m.tenant_id
             AND  r.is_active), 99)::int AS rank
FROM   identity.tenant_memberships m
JOIN   identity.persons p ON p.id = m.person_id
WHERE  m.tenant_id = $1
  AND  ($3::boolean OR m.id = ANY($2::uuid[]))
ORDER  BY m.id
`

// Members satisfies targetplan.MemberLister.
func (b targetPeople) Members(ctx context.Context, tenantID tenant.ID, ids []string, all bool) ([]targetplan.Member, error) {
	tid, err := pgconv.ParseUUID("target people: tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	asked, err := pgconv.ParseUUIDs("target people: member id", ids)
	if err != nil {
		return nil, err
	}
	out := []targetplan.Member{}
	err = b.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := tx.Query(ctx, targetPeopleSQL, tid, asked, all, role.SystemRoles.Tenant.CompanyOwner)
		if qerr != nil {
			return fmt.Errorf("target people: query: %w", qerr)
		}
		defer rows.Close()
		for rows.Next() {
			var (
				id, person, manager pgtype.UUID
				first, last, status string
				rank                int
			)
			if serr := rows.Scan(&id, &person, &first, &last, &status, &manager, &rank); serr != nil {
				return fmt.Errorf("target people: scan: %w", serr)
			}
			m := targetplan.Member{
				MembershipID: uuid.UUID(id.Bytes).String(), PersonID: uuid.UUID(person.Bytes).String(),
				Name: strings.TrimSpace(first + " " + last), Active: status == "active", Rank: rank,
			}
			if manager.Valid {
				m.ReportsTo = uuid.UUID(manager.Bytes).String()
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, err
}

// Sellers satisfies targetplan.MemberLister: the members whose roles hold crm.leads.manage
// (one read of the company's holders), then, of the others, those a lead is assigned to now
// (one probe per member). Two statements whatever the number of members.
func (b targetPeople) Sellers(ctx context.Context, tenantID tenant.ID, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	holders, err := b.holders.ActiveMembershipsHoldingAny(ctx, tenantID, []string{permission.IdentityPermissions.Crm.Leads.Manage})
	if err != nil {
		return nil, fmt.Errorf("target people: lead workers: %w", err)
	}
	held := make(map[string]bool, len(holders))
	for _, h := range holders {
		held[h.String()] = true
	}
	var rest []string
	for _, id := range ids {
		if held[id] {
			out[id] = true
		} else {
			rest = append(rest, id)
		}
	}
	owning, err := b.owners.Holding(ctx, tenantID, rest)
	if err != nil {
		return nil, fmt.Errorf("target people: lead owners: %w", err)
	}
	for id := range owning {
		out[id] = true
	}
	return out, nil
}

// targetProducts answers targetplan.Products from inventory.products.
type targetProducts struct{ tx *pg.Transactor }

var _ targetplan.Products = targetProducts{}

const targetProductsSQL = `
SELECT id, name, (is_active AND NOT is_deleted)
FROM   inventory.products
WHERE  tenant_id = $1
  AND  id = ANY($2::uuid[])
`

func (b targetProducts) read(ctx context.Context, tenantID tenant.ID, ids []string, keep func(name string, active bool) bool, put func(id string, name string, active bool)) error {
	tid, err := pgconv.ParseUUID("target products: tenant id", tenantID.String())
	if err != nil {
		return err
	}
	asked, err := pgconv.ParseUUIDs("target products: product id", ids)
	if err != nil {
		return err
	}
	return b.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := tx.Query(ctx, targetProductsSQL, tid, asked)
		if qerr != nil {
			return fmt.Errorf("target products: query: %w", qerr)
		}
		defer rows.Close()
		for rows.Next() {
			var (
				id     pgtype.UUID
				name   string
				active bool
			)
			if serr := rows.Scan(&id, &name, &active); serr != nil {
				return fmt.Errorf("target products: scan: %w", serr)
			}
			if keep(name, active) {
				put(uuid.UUID(id.Bytes).String(), name, active)
			}
		}
		return rows.Err()
	})
}

// ProductNames satisfies targetplan.Products.
func (b targetProducts) ProductNames(ctx context.Context, tenantID tenant.ID, ids []string) (map[string]string, error) {
	out := map[string]string{}
	err := b.read(ctx, tenantID, ids, func(string, bool) bool { return true }, func(id, name string, _ bool) { out[id] = name })
	return out, err
}

// ActiveProducts satisfies targetplan.Products.
func (b targetProducts) ActiveProducts(ctx context.Context, tenantID tenant.ID, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	err := b.read(ctx, tenantID, ids, func(_ string, active bool) bool { return active }, func(id, _ string, _ bool) { out[id] = true })
	return out, err
}

// homeTargets answers homequery.TargetCounter with Orders' count of the members still without a
// target (the same people and reach the targets grid uses).
type homeTargets struct {
	count ordersquery.CountTargetsToSetHandler
}

var _ homequery.TargetCounter = homeTargets{}

// ToSet satisfies homequery.TargetCounter.
func (h homeTargets) ToSet(ctx context.Context, tenantID tenancy.ID, reach leadscope.Reach, period string) (int64, error) {
	return h.count.Handle(ctx, ordersquery.CountTargetsToSetQuery{TenantID: tenant.ID(string(tenantID)), Reach: reach, Period: period})
}
