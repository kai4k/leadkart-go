// actor_directory_pg.go — pg-backed [query.ActorDirectory].

package adapters

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ActorDirectoryPG implements [query.ActorDirectory]. The company lookup runs under the TENANT scope
// (RLS on identity.tenant_memberships, the tenant bound again in the SQL); the person lookup reads
// identity.persons, which is global and not behind row-level security.
type ActorDirectoryPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewActorDirectoryPG wires the adapter.
func NewActorDirectoryPG(pool *pgxpool.Pool, tx *pg.Transactor) *ActorDirectoryPG {
	if pool == nil || tx == nil {
		panic("adapters: NewActorDirectoryPG pool and transactor required")
	}
	return &ActorDirectoryPG{tx: tx, q: db.New(pool)}
}

var _ query.ActorDirectory = (*ActorDirectoryPG)(nil)

// InTenant satisfies [query.ActorDirectory]: one read for the page.
func (d *ActorDirectoryPG) InTenant(ctx context.Context, tenantID tenant.ID, people []person.ID) ([]query.ActorRef, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("actor directory: tenant id: %w", err)
	}
	asked, err := pgPersonIDs(people)
	if err != nil {
		return nil, err
	}
	var out []query.ActorRef
	err = d.tx.WithinTxPgx(tenancy.WithID(ctx, tenancy.ID(tenantID.String())), pg.TxScopeTenant, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := d.q.WithTx(tx).ListActorsInTenantByPersons(ctx, db.ListActorsInTenantByPersonsParams{TenantID: pgconv.PgUUID(tid), PersonIds: asked})
		if qerr != nil {
			return qerr
		}
		out = make([]query.ActorRef, 0, len(rows))
		for _, r := range rows {
			out = append(out, query.ActorRef{
				PersonID:     person.ID(pgconv.UUIDFromPg(r.PersonID).String()),
				MembershipID: membership.ID(pgconv.UUIDFromPg(r.MembershipID).String()),
				Name:         displayName(r.FirstName, r.LastName),
			})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("actor directory: %w", err)
	}
	return out, nil
}

// Persons satisfies [query.ActorDirectory]: one read for the page.
func (d *ActorDirectoryPG) Persons(ctx context.Context, people []person.ID) ([]query.ActorRef, error) {
	asked, err := pgPersonIDs(people)
	if err != nil {
		return nil, err
	}
	rows, err := d.q.ListPersonNamesByIDs(ctx, asked)
	if err != nil {
		return nil, fmt.Errorf("actor directory: persons: %w", err)
	}
	out := make([]query.ActorRef, 0, len(rows))
	for _, r := range rows {
		out = append(out, query.ActorRef{PersonID: person.ID(pgconv.UUIDFromPg(r.ID).String()), Name: displayName(r.FirstName, r.LastName)})
	}
	return out, nil
}

func pgPersonIDs(people []person.ID) ([]pgtype.UUID, error) {
	out := make([]pgtype.UUID, 0, len(people))
	for _, id := range people {
		u, err := uuid.Parse(id.String())
		if err != nil {
			return nil, fmt.Errorf("actor directory: person id %q: %w", id, err)
		}
		out = append(out, pgconv.PgUUID(u))
	}
	return out, nil
}

func displayName(first, last string) string { return strings.TrimSpace(first + " " + last) }
