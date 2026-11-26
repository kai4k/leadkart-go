// home_facts_pg.go — the CRM side of the Home summary (web contract A-1): what this
// module states about its own leads, as [homefacts.LeadFacts]. One statement in one
// tenant transaction (RLS binds as well as the tenant_id predicate).

package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
)

// HomeFacts is the pgx/sqlc-backed [homefacts.LeadNamer].
type HomeFacts struct {
	tx *pg.Transactor
	q  *db.Queries
}

var _ homefacts.LeadNamer = (*HomeFacts)(nil)

// NewHomeFacts wires the reader.
func NewHomeFacts(pool *pgxpool.Pool, tx *pg.Transactor) *HomeFacts {
	return &HomeFacts{tx: tx, q: db.New(pool)}
}

// Names satisfies [homefacts.LeadNamer]. An id that is not a lead of the tenant is
// simply absent from the answer.
func (h *HomeFacts) Names(ctx context.Context, tenantID tenancy.ID, leadIDs []string) (map[string]homefacts.LeadName, error) {
	out := make(map[string]homefacts.LeadName, len(leadIDs))
	if len(leadIDs) == 0 {
		return out, nil
	}
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return nil, fmt.Errorf("crm home: parse tenant id: %w", err)
	}
	ids := make([]pgtype.UUID, 0, len(leadIDs))
	for _, s := range leadIDs {
		id, perr := uuid.Parse(s)
		if perr != nil {
			return nil, fmt.Errorf("crm home: parse lead id %q: %w", s, perr)
		}
		ids = append(ids, pgconv.PgUUID(id))
	}
	err = h.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := h.q.WithTx(tx).HomeLeadNames(ctx, db.HomeLeadNamesParams{TenantID: pgconv.PgUUID(tid), LeadIds: ids})
		if qerr != nil {
			return fmt.Errorf("crm home: lead names: %w", qerr)
		}
		for _, row := range rows {
			out[uuid.UUID(row.ID.Bytes).String()] = homefacts.LeadName{Name: row.ContactName, City: row.City}
		}
		return nil
	})
	return out, err
}
