package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// AddMany satisfies [supplier.Repository]: the suppliers of one workbook import chunk, all of tenantID,
// in ONE multi-row INSERT ... SELECT FROM unnest (InsertSuppliers; ADR 0080: never COPY), joining the
// chunk's transaction when ctx carries one, else its own tenant transaction. Their Registered events drain
// as one batched integration event, in the same transaction. A second live supplier of a GSTIN is
// [supplier.ErrGSTINTaken], a key already on a supplier [supplier.ErrSourceKeyTaken].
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
			if isUnique(err, uqSourceKey) {
				return supplier.ErrSourceKeyTaken
			}
			return fmt.Errorf("supplier repo: insert many: %w", err)
		}
		var events []any
		for _, s := range ss {
			events = append(events, toAny(s.PullEvents())...)
		}
		return drainEvents(ctx, tx, tenantID, events)
	})
}

// insertSuppliersParams is the column arrays of [SupplierRepository.AddMany], one element per supplier.
// A supplier of another tenant, or one no import landed (it has no origin), is refused.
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
		case s.Origin() == nil:
			return db.InsertSuppliersParams{}, fmt.Errorf("supplier repo: insert many: supplier %s was not landed by an import", s.ID())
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
		rows.ImportIds = append(rows.ImportIds, pgconv.PgUUID(s.Origin().ImportID))
		rows.SourceKeys = append(rows.SourceKeys, s.Origin().SourceKey)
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

// ListIDsBySourceKeys satisfies [supplier.Repository]: the keys among keys that a supplier of tenantID
// carries, with its id; it joins the transaction on ctx.
func (r *SupplierRepository) ListIDsBySourceKeys(ctx context.Context, tenantID tenant.ID, keys []string) (map[string]supplier.Keyed, error) {
	out := map[string]supplier.Keyed{}
	if len(keys) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("supplier repo: %w", err)
	}
	err = runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListSupplierIDsBySourceKeys(ctx, db.ListSupplierIDsBySourceKeysParams{TenantID: tid, Keys: keys})
		if err != nil {
			return fmt.Errorf("supplier repo: ids by source keys: %w", err)
		}
		for _, row := range rows {
			out[row.SourceKey] = supplier.Keyed{ID: supplier.ID(pgconv.UUIDFromPg(row.ID).String()), ImportID: pgconv.UUIDFromPg(row.ImportID)}
		}
		return nil
	})
	return out, err
}

// ListPaymentTermsByIDs satisfies [supplier.Repository]: the payment terms of the suppliers of tenantID
// among ids (an id of no supplier of the company is absent); it joins the transaction on ctx.
func (r *SupplierRepository) ListPaymentTermsByIDs(ctx context.Context, tenantID tenant.ID, ids []supplier.ID) (map[supplier.ID]supplier.PaymentTerms, error) {
	out := make(map[supplier.ID]supplier.PaymentTerms, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("supplier repo: %w", err)
	}
	uids := make([]pgtype.UUID, len(ids))
	for i, id := range ids {
		if uids[i], err = pgconv.ParseUUID("supplier id", id.String()); err != nil {
			return nil, fmt.Errorf("supplier repo: %w", err)
		}
	}
	err = runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListSupplierTermsByIDs(ctx, db.ListSupplierTermsByIDsParams{TenantID: tid, Ids: uids})
		if err != nil {
			return fmt.Errorf("supplier repo: payment terms: %w", err)
		}
		for _, row := range rows {
			out[supplier.ID(pgconv.UUIDFromPg(row.ID).String())] = supplier.PaymentTerms{Days: int(row.PaymentTermsDays),
				MSME: supplier.MSMECategory(row.MsmeCategory)}
		}
		return nil
	})
	return out, err
}
