// Transactions here are tenant-bound (TxScopeTenant semantics) through WithinTxPgxTenant.

package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	db "github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// ListMergedInto names the duplicates a lead absorbed.
func (r *CrmLeadRepository) ListMergedInto(ctx context.Context, tenantID tenancy.ID, id crmlead.ID) ([]crmlead.ID, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("crm merged leads: tenant id: %w", err)
	}
	lid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("crm merged leads: lead id: %w", err)
	}
	var out []crmlead.ID
	err = r.tx.WithinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListLeadIDsMergedInto(ctx, db.ListLeadIDsMergedIntoParams{TenantID: pgconv.PgUUID(tid), Winner: pgconv.PgUUID(lid)})
		if err != nil {
			return fmt.Errorf("crm merged leads: %w", err)
		}
		out = make([]crmlead.ID, len(rows))
		for i, row := range rows {
			out[i] = crmlead.ID(uuid.UUID(row.Bytes).String())
		}
		return nil
	})
	return out, err
}

// ListDuplicates returns up to limit leads of the given assignees (nil: every lead) that may be the same
// customer as the keys, and how many other leads match.
func (r *CrmLeadRepository) ListDuplicates(ctx context.Context, tenantID tenancy.ID, k query.DuplicateKeys, assignees []string, limit int) ([]query.DuplicateLead, int, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, 0, fmt.Errorf("crm duplicates: tenant id: %w", err)
	}
	var members []pgtype.UUID
	var pool bool
	if assignees != nil {
		var ids []string
		ids, pool = poolEntry(assignees)
		if members, err = memberUUIDs(ids); err != nil {
			return nil, 0, err
		}
	}
	exclude := uuid.Nil
	if !k.Exclude.IsZero() {
		if exclude, err = uuid.Parse(k.Exclude.String()); err != nil {
			return nil, 0, fmt.Errorf("crm duplicates: lead id: %w", err)
		}
	}
	var out []query.DuplicateLead
	hidden := 0
	err = r.tx.WithinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListDuplicateCandidates(ctx, db.ListDuplicateCandidatesParams{
			TenantID: pgconv.PgUUID(tid), Exclude: pgconv.PgUUID(exclude),
			PhoneKey: k.PhoneKey, GstinKey: k.GSTINKey, CityKey: k.CityKey,
			NameFrom: k.NamePrefix, NameTo: k.NamePrefix + "\U0010FFFF",
			Assignees: members, Pool: pool, RowLimit: int32(limit), //nolint:gosec // G115: a handful of rows.
		})
		if err != nil {
			return fmt.Errorf("crm duplicates: %w", err)
		}
		for _, row := range rows {
			hidden = int(row.HiddenTotal)
			if !row.Visible {
				continue
			}
			d := query.DuplicateLead{
				ID: uuid.UUID(row.ID.Bytes).String(), ContactName: row.ContactName, City: row.City, Stage: row.Stage, Reasons: row.Reasons,
			}
			if row.PhoneE164 != nil {
				d.PhoneE164 = *row.PhoneE164
			}
			if row.Gstin != nil {
				d.GSTIN = *row.Gstin
			}
			if row.AssigneeMembershipID.Valid {
				d.AssigneeMembershipID = uuid.UUID(row.AssigneeMembershipID.Bytes).String()
			}
			out = append(out, d)
		}
		return nil
	})
	return out, hidden, err
}
