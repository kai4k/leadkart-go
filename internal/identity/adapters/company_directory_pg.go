// company_directory_pg.go — pg-backed [query.CompanyNamer].

package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CompanyDirectoryPG implements [query.CompanyNamer] with one primary-key read for the page.
// identity.tenants is the directory itself and not behind row-level security, so the ids asked are
// the predicate; the platform-gated HTTP boundary decides who may ask.
type CompanyDirectoryPG struct {
	q *db.Queries
}

// NewCompanyDirectoryPG wires the adapter.
func NewCompanyDirectoryPG(pool *pgxpool.Pool) *CompanyDirectoryPG {
	if pool == nil {
		panic("adapters: NewCompanyDirectoryPG pool required")
	}
	return &CompanyDirectoryPG{q: db.New(pool)}
}

var _ query.CompanyNamer = (*CompanyDirectoryPG)(nil)

// Companies satisfies [query.CompanyNamer]: a company that does not exist is absent.
func (d *CompanyDirectoryPG) Companies(ctx context.Context, ids []tenant.ID) ([]query.CompanyRef, error) {
	asked := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		u, err := uuid.Parse(id.String())
		if err != nil {
			return nil, fmt.Errorf("company directory: tenant id %q: %w", id, err)
		}
		asked = append(asked, pgconv.PgUUID(u))
	}
	rows, err := d.q.ListTenantNamesByIDs(ctx, asked)
	if err != nil {
		return nil, fmt.Errorf("company directory: %w", err)
	}
	out := make([]query.CompanyRef, 0, len(rows))
	for _, r := range rows {
		out = append(out, query.CompanyRef{ID: tenant.ID(pgconv.UUIDFromPg(r.ID).String()), Slug: r.Slug, DisplayName: r.DisplayName})
	}
	return out, nil
}
