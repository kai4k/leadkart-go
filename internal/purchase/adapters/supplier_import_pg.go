package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// AddMany satisfies [supplier.Repository]: the suppliers of one workbook import chunk, all of tenantID,
// in ONE multi-row INSERT ... SELECT FROM unnest (InsertSuppliers; ADR 0080: never COPY), joining the
// chunk's transaction when ctx carries one, else its own tenant transaction. A second live supplier of a
// GSTIN is [supplier.ErrGSTINTaken].
func (r *SupplierRepository) AddMany(ctx context.Context, tenantID tenant.ID, ss []*supplier.Supplier) error {
	if len(ss) == 0 {
		return nil
	}
	rows, err := insertSuppliersParams(tenantID, ss)
	if err != nil {
		return err
	}
	return runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.q.WithTx(tx).InsertSuppliers(ctx, rows); err != nil {
			if isUnique(err, uqLiveGSTIN) {
				return supplier.ErrGSTINTaken
			}
			return fmt.Errorf("supplier repo: insert many: %w", err)
		}
		return nil
	})
}

// insertSuppliersParams is the column arrays of [SupplierRepository.AddMany], one element per supplier.
// A supplier of another tenant, or one with events (the statement would lose them), is refused.
func insertSuppliersParams(tenantID tenant.ID, ss []*supplier.Supplier) (db.InsertSuppliersParams, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return db.InsertSuppliersParams{}, fmt.Errorf("supplier repo: %w", err)
	}
	n := len(ss)
	texts := func() []string { return make([]string, 0, n) }
	rows := db.InsertSuppliersParams{TenantID: tid, Names: texts(), Kinds: texts(), Gstins: texts(), Pans: texts(),
		StateCodes: texts(), Addresses: texts(), Phones: texts(), Emails: texts(), DrugLicences: texts(), MfgLicences: texts()}
	for _, s := range ss {
		switch {
		case s.TenantID() != tenantID:
			return db.InsertSuppliersParams{}, fmt.Errorf("supplier repo: insert many: a supplier of %s in the chunk of %s", s.TenantID(), tenantID)
		// draining is safe: a supplier with events fails the whole chunk, and one without has nothing to lose
		case len(s.PullEvents()) > 0:
			return db.InsertSuppliersParams{}, fmt.Errorf("supplier repo: insert many: supplier %s has events this path would lose", s.ID())
		}
		id, err := pgconv.ParseUUID("supplier id", s.ID().String())
		if err != nil {
			return db.InsertSuppliersParams{}, fmt.Errorf("supplier repo: %w", err)
		}
		by, err := optUUID(s.CreatedBy().String())
		if err != nil {
			return db.InsertSuppliersParams{}, fmt.Errorf("supplier repo: created_by: %w", err)
		}
		d := s.Details()
		rows.Ids = append(rows.Ids, id)
		rows.Names = append(rows.Names, d.Name)
		rows.Kinds = append(rows.Kinds, string(d.Kind))
		rows.Gstins = append(rows.Gstins, d.GSTIN)
		rows.Pans = append(rows.Pans, d.PAN)
		rows.StateCodes = append(rows.StateCodes, d.StateCode)
		rows.Addresses = append(rows.Addresses, d.Address)
		rows.Phones = append(rows.Phones, d.Phone)
		rows.Emails = append(rows.Emails, d.Email)
		rows.PaymentTermsDays = append(rows.PaymentTermsDays, int32(d.PaymentTermsDays)) //nolint:gosec // bounded 0..365 by the aggregate
		rows.DrugLicences = append(rows.DrugLicences, d.DrugLicence)
		rows.MfgLicences = append(rows.MfgLicences, d.MfgLicence)
		rows.Actives = append(rows.Actives, s.IsActive())
		rows.CreatedAts = append(rows.CreatedAts, pgconv.PgRequiredTimestamp(s.CreatedAt()))
		rows.CreatedByMembershipIds = append(rows.CreatedByMembershipIds, by)
		rows.OperatorPersonIds = append(rows.OperatorPersonIds, pgconv.PgUUIDOrNull(s.OperatorPersonID()))
	}
	return rows, nil
}

// ListLiveGSTINs satisfies [supplier.Repository]: the GSTINs among gstins a live supplier of tenantID
// holds, with its id; it joins the transaction on ctx.
func (r *SupplierRepository) ListLiveGSTINs(ctx context.Context, tenantID tenant.ID, gstins []string) (map[string]supplier.ID, error) {
	out := map[string]supplier.ID{}
	if len(gstins) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("supplier repo: %w", err)
	}
	err = runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListLiveSupplierGSTINs(ctx, db.ListLiveSupplierGSTINsParams{TenantID: tid, Gstins: gstins})
		if err != nil {
			return fmt.Errorf("supplier repo: live gstins: %w", err)
		}
		for _, row := range rows {
			out[row.Gstin] = supplier.ID(pgconv.UUIDFromPg(row.ID).String())
		}
		return nil
	})
	return out, err
}
