package adapters

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/adapters/db"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
)

// ClaimedKeys is the claimed-keys read model over imports.claimed_keys (design 2026-12-12 §4.2.3): the
// keys the records carry, fed by the chunk events. Every method joins the tenant transaction on ctx (a
// chunk's apply), else opens a tenant transaction of its own; row-level security and an explicit
// tenant predicate both confine it to the company.
type ClaimedKeys struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewClaimedKeys wires the read model.
func NewClaimedKeys(pool *pgxpool.Pool, tx *pg.Transactor) *ClaimedKeys {
	return &ClaimedKeys{tx: tx, q: db.New(pool)}
}

var _ command.ClaimedKeys = (*ClaimedKeys)(nil)

// runInTx runs fn in the caller's tenant transaction, or a new one (a join, ADR 0047).
func (c *ClaimedKeys) runInTx(ctx context.Context, tenantID tenant.ID, fn func(ctx context.Context, q *db.Queries) error) error {
	return c.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, c.q.WithTx(tx))
	})
}

// AddMissing satisfies [command.ClaimedKeys]: one INSERT ... SELECT FROM unnest, ON CONFLICT DO
// NOTHING, in (source key) order so two applies never deadlock. A key there already stays as it is.
func (c *ClaimedKeys) AddMissing(ctx context.Context, tenantID tenant.ID, kind bulkimport.Kind, claims []bulkimport.Claim) error {
	if len(claims) == 0 {
		return nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return err
	}
	sorted := slices.Clone(claims)
	slices.SortFunc(sorted, func(a, b bulkimport.Claim) int { return cmp.Compare(a.SourceKey, b.SourceKey) })
	p := db.InsertClaimedKeysParams{TenantID: tid}
	for _, cl := range sorted {
		rid, err := pgconv.ParseUUID("record id", cl.RecordID)
		if err != nil {
			return err
		}
		p.Kinds = append(p.Kinds, string(kind))
		p.SourceKeys = append(p.SourceKeys, cl.SourceKey)
		p.RecordIds = append(p.RecordIds, rid)
	}
	err = c.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		_, qerr := q.InsertClaimedKeys(ctx, p)
		return qerr
	})
	if err != nil {
		return fmt.Errorf("claimed keys: add: %w", err)
	}
	return nil
}

// ListByKeys satisfies [command.ClaimedKeys]: key → record id of the keys of kind that are claimed.
func (c *ClaimedKeys) ListByKeys(ctx context.Context, tenantID tenant.ID, kind bulkimport.Kind, keys []string) (map[string]string, error) {
	if len(keys) == 0 {
		return map[string]string{}, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(keys))
	err = c.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		rows, qerr := q.ListClaimedKeys(ctx, db.ListClaimedKeysParams{TenantID: tid, Kind: string(kind), SourceKeys: keys})
		if qerr != nil {
			return qerr
		}
		for _, row := range rows {
			out[row.SourceKey] = pgconv.UUIDFromPg(row.RecordID).String()
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("claimed keys: list: %w", err)
	}
	return out, nil
}
