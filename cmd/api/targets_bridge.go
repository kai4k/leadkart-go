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

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
)

// targetPeople answers targetplan.MemberLister from identity.tenant_memberships.
type targetPeople struct{ tx *pg.Transactor }

var _ targetplan.MemberLister = targetPeople{}

const targetPeopleSQL = `
SELECT m.id, m.person_id, p.first_name, p.last_name, m.status, m.reports_to
FROM   identity.tenant_memberships m
JOIN   identity.persons p ON p.id = m.person_id
WHERE  m.tenant_id = $1
  AND  ($3::boolean OR m.id = ANY($2::uuid[]))
ORDER  BY m.id
`

// Members satisfies targetplan.MemberLister.
func (b targetPeople) Members(ctx context.Context, tenantID tenant.ID, ids []string, all bool) ([]targetplan.Member, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("target people: parse tenant id %q: %w", tenantID, err)
	}
	asked, err := parseUUIDs(ids)
	if err != nil {
		return nil, err
	}
	out := []targetplan.Member{}
	err = b.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := tx.Query(ctx, targetPeopleSQL, pgtype.UUID{Bytes: tid, Valid: true}, asked, all)
		if qerr != nil {
			return fmt.Errorf("target people: query: %w", qerr)
		}
		defer rows.Close()
		for rows.Next() {
			var (
				id, person, manager pgtype.UUID
				first, last, status string
			)
			if serr := rows.Scan(&id, &person, &first, &last, &status, &manager); serr != nil {
				return fmt.Errorf("target people: scan: %w", serr)
			}
			m := targetplan.Member{
				MembershipID: uuid.UUID(id.Bytes).String(), PersonID: uuid.UUID(person.Bytes).String(),
				Name: strings.TrimSpace(first + " " + last), Active: status == "active",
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
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return fmt.Errorf("target products: parse tenant id %q: %w", tenantID, err)
	}
	asked, err := parseUUIDs(ids)
	if err != nil {
		return err
	}
	return b.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := tx.Query(ctx, targetProductsSQL, pgtype.UUID{Bytes: tid, Valid: true}, asked)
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

func parseUUIDs(ids []string) ([]pgtype.UUID, error) {
	out := make([]pgtype.UUID, 0, len(ids))
	for _, s := range ids {
		u, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("parse id %q: %w", s, err)
		}
		out = append(out, pgtype.UUID{Bytes: u, Valid: true})
	}
	return out, nil
}
