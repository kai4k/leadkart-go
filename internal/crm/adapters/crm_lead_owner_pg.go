package adapters

import (
	"cmp"
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// Tenant-scoped via TxScopeTenant (the tenant transaction helper below); RLS filters rows by the app.tenant_id GUC.
var _ crmlead.OwnerWaits = (*CrmLeadRepository)(nil)

// runInTx runs fn on the transaction on ctx, or on one of its own bound to tenantID.
func (r *CrmLeadRepository) runInTx(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), fn)
}

// ListIDsByPendingOwners satisfies [crmlead.OwnerWaits] (ListCrmLeadIDsByPendingOwners, on the two partial
// indexes).
func (r *CrmLeadRepository) ListIDsByPendingOwners(ctx context.Context, tenantID tenancy.ID, keys crmlead.OwnerKeySet, after crmlead.ID, limit int) ([]crmlead.ID, error) {
	if keys.IsEmpty() || limit <= 0 {
		return nil, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("crm lead repo: %w", err)
	}
	// the nil uuid sorts first
	afterID, err := pgconv.ParseUUID("after lead id", cmp.Or(after.String(), uuid.Nil.String()))
	if err != nil {
		return nil, fmt.Errorf("crm lead repo: %w", err)
	}
	var out []crmlead.ID
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		ids, err := r.q.WithTx(tx).ListCrmLeadIDsByPendingOwners(ctx, db.ListCrmLeadIDsByPendingOwnersParams{
			TenantID: tid, Mobiles: notNilStrings(keys.Mobiles), Emails: notNilStrings(keys.Emails), AfterID: afterID, RowLimit: int32(min(limit, 1<<30)), //nolint:gosec // clamped below 2^30
		})
		if err != nil {
			return fmt.Errorf("crm lead repo: ids by pending owners: %w", err)
		}
		for _, id := range ids {
			out = append(out, crmlead.ID(pgconv.UUIDFromPg(id).String()))
		}
		return nil
	})
	return out, err
}

// ListPendingOwners satisfies [crmlead.OwnerWaits]: the customers locked in id order (ListPendingOwnersOfCrmLeads).
func (r *CrmLeadRepository) ListPendingOwners(ctx context.Context, tenantID tenancy.ID, ids []crmlead.ID) (map[crmlead.ID]crmlead.OwnerKeys, error) {
	out := map[crmlead.ID]crmlead.OwnerKeys{}
	if len(ids) == 0 {
		return out, nil
	}
	pids, err := leadUUIDs(ids)
	if err != nil {
		return nil, err
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("crm lead repo: %w", err)
	}
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListPendingOwnersOfCrmLeads(ctx, db.ListPendingOwnersOfCrmLeadsParams{TenantID: tid, Ids: pids})
		if err != nil {
			return fmt.Errorf("crm lead repo: pending owners: %w", err)
		}
		for _, row := range rows {
			out[crmlead.ID(pgconv.UUIDFromPg(row.ID).String())] = crmlead.OwnerKeys{Mobile: row.PendingOwnerMobile, Email: row.PendingOwnerEmail}
		}
		return nil
	})
	return out, err
}

// UpdateByIDs satisfies [crmlead.OwnerWaits]: the leads locked in id order (ListCrmLeadsForUpdate), the
// changed ones written by ONE narrow statement (UpdateCrmLeadOwners: the assignee and the keys), their
// events drained together. A change that records anything but an assignment is refused: the statement
// would not store it.
func (r *CrmLeadRepository) UpdateByIDs(ctx context.Context, tenantID tenancy.ID, ids []crmlead.ID, updateFn func(*crmlead.CrmLead) (bool, error)) error {
	if len(ids) == 0 {
		return nil
	}
	pids, err := leadUUIDs(ids)
	if err != nil {
		return err
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.updateOwnersOnTx(ctx, tx, tenantID, pids, updateFn)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return r.updateOwnersOnTx(ctx, tx, tenantID, pids, updateFn)
	})
}

func (r *CrmLeadRepository) updateOwnersOnTx(ctx context.Context, tx pgx.Tx, tenantID tenancy.ID, pids []pgtype.UUID, updateFn func(*crmlead.CrmLead) (bool, error)) error {
	q := r.q.WithTx(tx)
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return fmt.Errorf("crm lead repo: %w", err)
	}
	rows, err := q.ListCrmLeadsForUpdate(ctx, db.ListCrmLeadsForUpdateParams{TenantID: tid, Ids: pids})
	if err != nil {
		return fmt.Errorf("crm lead repo: lock many: %w", err)
	}
	var (
		changed []*crmlead.CrmLead
		args    db.UpdateCrmLeadOwnersParams
	)
	for _, row := range rows {
		l, err := rowToLead(row)
		if err != nil {
			return err
		}
		if l.TenantID() != tenantID {
			continue
		}
		persist, err := updateFn(l)
		if err != nil {
			return err
		}
		if !persist {
			l.PullEvents()
			continue
		}
		changed = append(changed, l)
		args.Ids = append(args.Ids, row.ID)
		args.AssigneeMembershipIds = append(args.AssigneeMembershipIds, uuidParamOpt(l.AssigneeMembershipID()))
		args.AssignedAts = append(args.AssignedAts, pgconv.PgTimestamp(l.AssignedAt()))
		args.AssignmentVersions = append(args.AssignmentVersions, l.AssignmentVersion())
		args.PendingOwnerMobiles = append(args.PendingOwnerMobiles, l.PendingOwner().Mobile)
		args.PendingOwnerEmails = append(args.PendingOwnerEmails, l.PendingOwner().Email)
	}
	if len(changed) == 0 {
		return nil
	}
	if err := ownerChangesOnly(changed); err != nil {
		return err
	}
	if err := q.UpdateCrmLeadOwners(ctx, args); err != nil {
		return fmt.Errorf("crm lead repo: update owners: %w", err)
	}
	return drainLeadsEvents(ctx, tx, tenantID, changed)
}

// ownerChangesOnly refuses a lead that recorded anything but an assignment (UpdateCrmLeadOwners writes the
// owner columns only).
func ownerChangesOnly(ls []*crmlead.CrmLead) error {
	for _, l := range ls {
		if !l.OnlyAssignmentsPending() {
			return fmt.Errorf("crm lead repo: update owners: lead %s changed more than its owner", l.ID())
		}
	}
	return nil
}

func leadUUIDs(ids []crmlead.ID) ([]pgtype.UUID, error) {
	out := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		p, err := pgconv.ParseUUID("lead id", id.String())
		if err != nil {
			return nil, fmt.Errorf("crm lead repo: %w", err)
		}
		out = append(out, p)
	}
	return out, nil
}
