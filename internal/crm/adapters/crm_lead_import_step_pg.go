package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

var _ command.ImportStepStore = (*CrmLeadRepository)(nil)

// Both methods run in the lead's tenant transaction (pg.TxScopeTenant: the GUC bound from the explicit tenant id, ADR 0062).

// PendingSteps satisfies [command.ImportStepStore]: the leads among ids that still carry the next step their
// import row named, in one statement (ListImportedLeadsPendingStep).
func (r *CrmLeadRepository) PendingSteps(ctx context.Context, tenantID tenant.ID, ids []string) ([]command.PendingStep, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("crm lead repo: %w", err)
	}
	uuids := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		u, err := pgconv.ParseUUID("lead id", id)
		if err != nil {
			return nil, fmt.Errorf("crm lead repo: %w", err)
		}
		uuids = append(uuids, u)
	}
	var out []command.PendingStep
	run := func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListImportedLeadsPendingStep(ctx, db.ListImportedLeadsPendingStepParams{TenantID: tid, Ids: uuids})
		if err != nil {
			return fmt.Errorf("crm lead repo: pending steps: %w", err)
		}
		for _, row := range rows {
			s := command.PendingStep{LeadID: pgconv.UUIDFromPg(row.ID).String(), Stage: row.Stage, ImportID: pgconv.UUIDFromPg(row.ImportID),
				SourceKey: deref(row.SourceKey), Note: deref(row.PendingNote), FollowUpAt: row.PendingFollowUpAt.Time}
			if row.AssigneeMembershipID.Valid {
				s.Owner = pgconv.UUIDFromPg(row.AssigneeMembershipID).String()
			}
			if row.CreatedByMembershipID.Valid {
				s.Importer = pgconv.UUIDFromPg(row.CreatedByMembershipID).String()
			}
			out = append(out, s)
		}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return out, run(ctx, tx)
	}
	return out, r.tx.WithinTxPgxTenant(ctx, tenantID.String(), run)
}

// ClearStep satisfies [command.ImportStepStore]: the lead forgets the next step its row named (idempotent).
func (r *CrmLeadRepository) ClearStep(ctx context.Context, tenantID tenant.ID, leadID string) error {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return fmt.Errorf("crm lead repo: %w", err)
	}
	lid, err := pgconv.ParseUUID("lead id", leadID)
	if err != nil {
		return fmt.Errorf("crm lead repo: %w", err)
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		if _, err := r.q.WithTx(tx).ClearImportedLeadPendingStep(ctx, db.ClearImportedLeadPendingStepParams{TenantID: tid, LeadID: lid}); err != nil {
			return fmt.Errorf("crm lead repo: clear step: %w", err)
		}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID.String(), run)
}
