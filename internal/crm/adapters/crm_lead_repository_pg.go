package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CrmLeadRepository is the pgx/sqlc-backed implementation of
// [crmlead.Repository]. Tenant-scoped — every read + write runs under
// [pg.TxScopeTenant] so the connection's `app.tenant_id` GUC binds
// before queries touch the table; Postgres RLS does the rest.
//
// Tenant scoping (ADR 0062 — TDL canon): the GUC is bound from an
// EXPLICIT tenantID Repository-method parameter via
// [pg.Transactor.WithinTxPgxTenant]. Add uses the aggregate's own
// TenantID (which the aggregate carries). ctx-tenancy.WithID is no
// longer required upstream.
//
// Domain↔row mapping lives here; sqlc-generated *db.Queries hold the
// SQL. Per ADR 0047, no app/ code imports this struct — handlers depend
// on [crmlead.Repository] (the interface).
type CrmLeadRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewCrmLeadRepository wires the repository against a pool + transactor.
func NewCrmLeadRepository(pool *pgxpool.Pool, tx *pg.Transactor) *CrmLeadRepository {
	return &CrmLeadRepository{pool: pool, tx: tx, q: db.New(pool)}
}

// Add satisfies [crmlead.Repository] — persists a brand-new CrmLead +
// drains its events into the outbox, all in one tx under tenant scope.
// Joins a surrounding UnitOfWork tx when ctx carries one (per ADR 0047
// + identity-side precedent).
//
// The aggregate carries its own TenantID — the GUC is bound from
// l.TenantID() (TDL canon per ADR 0062: tenantID flows through
// explicit values, not ctx).
func (r *CrmLeadRepository) Add(ctx context.Context, l *crmlead.CrmLead) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, l)
	}
	return r.tx.WithinTxPgxTenant(ctx, l.TenantID().String(), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, l)
	})
}

func (r *CrmLeadRepository) addOnTx(ctx context.Context, tx pgx.Tx, l *crmlead.CrmLead) error {
	q := r.q.WithTx(tx)
	if err := insertLeadRow(ctx, q, l); err != nil {
		return mapKeyAndPhone(err)
	}
	return drainLeadEvents(ctx, tx, l)
}

// mapKeyAndPhone maps the unique violations an insert may raise.
func mapKeyAndPhone(err error) error { return mapSourceKeyTaken(mapPhoneTaken(err)) }

// sourceKeyIndex is the unique index that stops two customers of a company sharing an import key.
const sourceKeyIndex = "uq_crm_leads_source_key"

// mapSourceKeyTaken turns the key guard's unique violation into the domain refusal; any other error passes through.
func mapSourceKeyTaken(err error) error {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == pg.SQLStateUniqueViolation && pgErr.ConstraintName == sourceKeyIndex {
		return crmlead.ErrSourceKeyTaken
	}
	return err
}

// sourceKeyOf is the key a lead was imported under; "" for one that was not.
func sourceKeyOf(l *crmlead.CrmLead) string {
	if o := l.Origin(); o != nil {
		return o.SourceKey
	}
	return ""
}

// originOf is the origin a row carries: nil unless an import landed it.
func originOf(row db.CrmCrmLead) *bulkimport.Origin {
	if row.SourceKey == nil || !row.ImportID.Valid {
		return nil
	}
	return &bulkimport.Origin{ImportID: pgconv.UUIDFromPg(row.ImportID), SourceKey: *row.SourceKey}
}

// phoneGuardIndex is the unique index that stops two hand-entered leads of a company sharing a phone.
const phoneGuardIndex = "uq_crm_leads_tenant_manual_phone"

// mapPhoneTaken turns the phone guard's unique violation into the domain refusal; any other error
// passes through.
func mapPhoneTaken(err error) error {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == pg.SQLStateUniqueViolation && pgErr.ConstraintName == phoneGuardIndex {
		return crmlead.ErrPhoneTaken
	}
	return err
}

var _ crmlead.PhoneFinder = (*CrmLeadRepository)(nil)

// FindByPhone satisfies [crmlead.PhoneFinder]: the oldest lead of the company holding phone, other
// than except (the lead being edited; "" when creating), or [crmlead.ErrNotFound].
func (r *CrmLeadRepository) FindByPhone(ctx context.Context, tenantID tenant.ID, phone string, except crmlead.ID) (crmlead.PhoneHolder, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return crmlead.PhoneHolder{}, fmt.Errorf("crm lead repo: parse tenant id %q: %w", tenantID, err)
	}
	var holder crmlead.PhoneHolder
	run := func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).FindLeadHoldingPhone(ctx, db.FindLeadHoldingPhoneParams{
			TenantID: pgconv.PgUUID(tid), Phone: phone, Except: uuidParamOpt(except.String()),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return crmlead.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("crm lead repo: find by phone: %w", err)
		}
		holder = crmlead.PhoneHolder{LeadID: crmlead.ID(pgconv.UUIDFromPg(row.ID).String()), AssigneeMembershipID: uuidStringOrEmpty(row.AssigneeMembershipID)}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return holder, run(ctx, tx)
	}
	return holder, r.tx.WithinTxPgxTenant(ctx, tenantID.String(), run)
}

// GetByID satisfies [crmlead.Repository]. Tenant-scoped read — GUC
// bound from the explicit tenantID parameter (TDL canon per ADR 0062).
func (r *CrmLeadRepository) GetByID(ctx context.Context, tenantID tenant.ID, id crmlead.ID) (*crmlead.CrmLead, error) {
	var out *crmlead.CrmLead
	err := r.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		got, err := loadLead(ctx, q, id, false)
		if err != nil {
			return err
		}
		out = got
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// GetBySourcePurchaseID satisfies [crmlead.Repository] — subscriber
// idempotency lookup. Tenant-scoped — GUC bound from the explicit
// tenantID parameter.
func (r *CrmLeadRepository) GetBySourcePurchaseID(ctx context.Context, tenantID tenant.ID, purchaseID string) (*crmlead.CrmLead, error) {
	pid, err := uuid.Parse(purchaseID)
	if err != nil {
		return nil, fmt.Errorf("crm lead repo: parse purchase_id %q: %w", purchaseID, err)
	}
	var out *crmlead.CrmLead
	err = r.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, err := q.GetCrmLeadByPurchaseID(ctx, pgconv.PgUUID(pid))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return crmlead.ErrNotFound
			}
			return fmt.Errorf("crm lead repo: get by purchase id: %w", err)
		}
		hydrated, hErr := rowToLead(row)
		if hErr != nil {
			return hErr
		}
		out = hydrated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateByID satisfies [crmlead.Repository] — TDL Sep 2024 UpdateFn
// pattern. Load → updateFn → persist (if shouldPersist) → drain events.
// All in one tenant-scoped transaction; joins a surrounding UoW when ctx
// carries one. GUC bound from the explicit tenantID parameter.
func (r *CrmLeadRepository) UpdateByID(
	ctx context.Context,
	tenantID tenant.ID,
	id crmlead.ID,
	updateFn func(*crmlead.CrmLead) (bool, error),
) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.updateOnTx(ctx, tx, id, updateFn)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		return r.updateOnTx(ctx, tx, id, updateFn)
	})
}

func (r *CrmLeadRepository) updateOnTx(
	ctx context.Context,
	tx pgx.Tx,
	id crmlead.ID,
	updateFn func(*crmlead.CrmLead) (bool, error),
) error {
	q := r.q.WithTx(tx)
	l, err := loadLead(ctx, q, id, true)
	if err != nil {
		return err
	}
	persist, err := updateFn(l)
	if err != nil {
		return err
	}
	if !persist {
		// Drain any event the closure emitted but the caller chose not
		// to persist — keeps aggregate-event state predictable.
		_ = l.PullEvents()
		return nil
	}
	if err := persistLeadState(ctx, q, l); err != nil {
		return mapPhoneTaken(err)
	}
	return drainLeadEvents(ctx, tx, l)
}

// ListPage satisfies [crmlead.Repository] — cursor-paginated list per
// ADR 0038. GUC bound from the explicit tenantID parameter (TDL canon
// per ADR 0062).
func (r *CrmLeadRepository) ListPage(
	ctx context.Context,
	tenantID tenant.ID,
	filter crmlead.ListFilter,
	cursor pagination.Cursor,
	pageSize int,
) (pagination.Page[*crmlead.CrmLead], error) {
	clamped := pagination.ClampPageSize(pageSize)
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return pagination.Page[*crmlead.CrmLead]{}, fmt.Errorf("crm lead repo: parse tenant id %q: %w", tenantID, err)
	}

	var rows []db.CrmCrmLead
	err = r.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		got, err := r.queryPage(ctx, r.q.WithTx(tx), pgconv.PgUUID(tid), filter, cursor, int32(clamped)+1) //nolint:gosec // clamped ≤ 200 by ClampPageSize; +1 is the peek-one-extra row of ADR 0038
		if err != nil {
			return fmt.Errorf("crm lead repo: list page: %w", err)
		}
		rows = got
		return nil
	})
	if err != nil {
		return pagination.Page[*crmlead.CrmLead]{}, err
	}

	hasMore := false
	if len(rows) > clamped {
		hasMore = true
		rows = rows[:clamped]
	}
	items := make([]*crmlead.CrmLead, 0, len(rows))
	for _, row := range rows {
		hydrated, hErr := rowToLead(row)
		if hErr != nil {
			return pagination.Page[*crmlead.CrmLead]{}, hErr
		}
		items = append(items, hydrated)
	}
	next := ""
	if hasMore && len(items) > 0 {
		last := items[len(items)-1]
		token, err := pagination.Encode(pagination.Cursor{SortValue: last.CreatedAt(), ID: last.ID().String()})
		if err != nil {
			return pagination.Page[*crmlead.CrmLead]{}, err
		}
		next = token
	}
	return pagination.Page[*crmlead.CrmLead]{
		Items:      items,
		HasMore:    hasMore,
		NextCursor: next,
	}, nil
}

// queryPage runs the list statement the filter calls for: the pool and the manual slice have
// statements of their own so their partial indexes serve them under any plan (see
// ListUnassignedCrmLeadsPage, ListManualCrmLeadsPage).
func (r *CrmLeadRepository) queryPage(ctx context.Context, q *db.Queries, tenant pgtype.UUID, f crmlead.ListFilter, cursor pagination.Cursor, limit int32) ([]db.CrmCrmLead, error) {
	purchasedOnly, manualOnly, importedOnly := f.Source == crmlead.SourcePurchased, f.Source == crmlead.SourceManual, f.Source == crmlead.SourceImported
	if f.BatchID != "" {
		batch, err := uuid.Parse(f.BatchID)
		if err != nil {
			return nil, fmt.Errorf("crm lead repo: parse batch id %q: %w", f.BatchID, err)
		}
		return q.ListBatchCrmLeadsPage(ctx, db.ListBatchCrmLeadsPageParams{
			TenantID:        tenant,
			BatchID:         pgconv.PgUUID(batch),
			PageSize:        limit,
			ProductRanges:   nullableTextArray(f.ProductRanges),
			DosageForms:     nullableTextArray(f.DosageForms),
			Stage:           pgconv.ZeroToNil(f.Stage.String()),
			Stages:          stagesParam(f.Stages),
			Temperature:     pgconv.ZeroToNil(f.Temperature.String()),
			City:            pgconv.ZeroToNil(f.City),
			Pincode:         pgconv.ZeroToNil(f.Pincode),
			BusinessType:    pgconv.ZeroToNil(f.BusinessType),
			MedicineSystem:  pgconv.ZeroToNil(f.MedicineSystem),
			NameQuery:       nameQueryPattern(f.NameQuery),
			Missing:         f.Missing,
			PurchasedOnly:   purchasedOnly,
			ManualOnly:      manualOnly,
			ImportedOnly:    importedOnly,
			Assignee:        uuidParamOpt(f.AssigneeMembershipID),
			SelfAssignees:   uuidArrayOpt(f.SelfFilter),
			SelfUnassigned:  slices.Contains(f.SelfFilter, crmlead.UnassignedPool),
			AssigneeIn:      uuidArrayOpt(f.AssigneeIn),
			CursorCreatedAt: pgconv.PgTimestamp(cursor.SortValue),
			CursorID:        uuidParamOpt(cursor.ID),
		})
	}
	if manualOnly && !f.UnassignedOnly {
		return q.ListManualCrmLeadsPage(ctx, db.ListManualCrmLeadsPageParams{
			TenantID:        tenant,
			PageSize:        limit,
			ProductRanges:   nullableTextArray(f.ProductRanges),
			DosageForms:     nullableTextArray(f.DosageForms),
			Stage:           pgconv.ZeroToNil(f.Stage.String()),
			Stages:          stagesParam(f.Stages),
			Temperature:     pgconv.ZeroToNil(f.Temperature.String()),
			City:            pgconv.ZeroToNil(f.City),
			Pincode:         pgconv.ZeroToNil(f.Pincode),
			BusinessType:    pgconv.ZeroToNil(f.BusinessType),
			MedicineSystem:  pgconv.ZeroToNil(f.MedicineSystem),
			NameQuery:       nameQueryPattern(f.NameQuery),
			Missing:         f.Missing,
			Assignee:        uuidParamOpt(f.AssigneeMembershipID),
			SelfAssignees:   uuidArrayOpt(f.SelfFilter),
			SelfUnassigned:  slices.Contains(f.SelfFilter, crmlead.UnassignedPool),
			AssigneeIn:      uuidArrayOpt(f.AssigneeIn),
			CursorCreatedAt: pgconv.PgTimestamp(cursor.SortValue),
			CursorID:        uuidParamOpt(cursor.ID),
		})
	}
	if f.UnassignedOnly {
		return q.ListUnassignedCrmLeadsPage(ctx, db.ListUnassignedCrmLeadsPageParams{
			TenantID:        tenant,
			PageSize:        limit,
			ProductRanges:   nullableTextArray(f.ProductRanges),
			DosageForms:     nullableTextArray(f.DosageForms),
			Stage:           pgconv.ZeroToNil(f.Stage.String()),
			Stages:          stagesParam(f.Stages),
			Temperature:     pgconv.ZeroToNil(f.Temperature.String()),
			City:            pgconv.ZeroToNil(f.City),
			Pincode:         pgconv.ZeroToNil(f.Pincode),
			BusinessType:    pgconv.ZeroToNil(f.BusinessType),
			MedicineSystem:  pgconv.ZeroToNil(f.MedicineSystem),
			NameQuery:       nameQueryPattern(f.NameQuery),
			Missing:         f.Missing,
			PurchasedOnly:   purchasedOnly,
			ManualOnly:      manualOnly,
			ImportedOnly:    importedOnly,
			CursorCreatedAt: pgconv.PgTimestamp(cursor.SortValue),
			CursorID:        uuidParamOpt(cursor.ID),
		})
	}
	if f.Missing != "" || importedOnly {
		// the customers (converted leads) through their own partial index; the pool and ?source=manual
		// went to their own statements above
		return q.ListCustomerCrmLeadsPage(ctx, db.ListCustomerCrmLeadsPageParams{
			TenantID:        tenant,
			PageSize:        limit,
			ProductRanges:   nullableTextArray(f.ProductRanges),
			DosageForms:     nullableTextArray(f.DosageForms),
			Stage:           pgconv.ZeroToNil(f.Stage.String()),
			Stages:          stagesParam(f.Stages),
			Temperature:     pgconv.ZeroToNil(f.Temperature.String()),
			City:            pgconv.ZeroToNil(f.City),
			Pincode:         pgconv.ZeroToNil(f.Pincode),
			BusinessType:    pgconv.ZeroToNil(f.BusinessType),
			MedicineSystem:  pgconv.ZeroToNil(f.MedicineSystem),
			NameQuery:       nameQueryPattern(f.NameQuery),
			Missing:         f.Missing,
			PurchasedOnly:   purchasedOnly,
			ImportedOnly:    importedOnly,
			Assignee:        uuidParamOpt(f.AssigneeMembershipID),
			SelfAssignees:   uuidArrayOpt(f.SelfFilter),
			SelfUnassigned:  slices.Contains(f.SelfFilter, crmlead.UnassignedPool),
			AssigneeIn:      uuidArrayOpt(f.AssigneeIn),
			CursorCreatedAt: pgconv.PgTimestamp(cursor.SortValue),
			CursorID:        uuidParamOpt(cursor.ID),
		})
	}
	return q.ListCrmLeadsPage(ctx, db.ListCrmLeadsPageParams{
		TenantID:        tenant,
		PageSize:        limit,
		ProductRanges:   nullableTextArray(f.ProductRanges),
		DosageForms:     nullableTextArray(f.DosageForms),
		Stage:           pgconv.ZeroToNil(f.Stage.String()),
		Stages:          stagesParam(f.Stages),
		Temperature:     pgconv.ZeroToNil(f.Temperature.String()),
		City:            pgconv.ZeroToNil(f.City),
		Pincode:         pgconv.ZeroToNil(f.Pincode),
		BusinessType:    pgconv.ZeroToNil(f.BusinessType),
		MedicineSystem:  pgconv.ZeroToNil(f.MedicineSystem),
		NameQuery:       nameQueryPattern(f.NameQuery),
		PurchasedOnly:   purchasedOnly,
		Assignee:        uuidParamOpt(f.AssigneeMembershipID),
		SelfAssignees:   uuidArrayOpt(f.SelfFilter),
		SelfUnassigned:  slices.Contains(f.SelfFilter, crmlead.UnassignedPool),
		AssigneeIn:      uuidArrayOpt(f.AssigneeIn),
		CursorCreatedAt: pgconv.PgTimestamp(cursor.SortValue),
		CursorID:        uuidParamOpt(cursor.ID),
	})
}

// ----- Helpers --------------------------------------------------------------

func loadLead(ctx context.Context, q *db.Queries, id crmlead.ID, forUpdate bool) (*crmlead.CrmLead, error) {
	lid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("crm lead repo: parse id %q: %w", id, err)
	}
	if forUpdate {
		row, err := q.GetCrmLeadByIDForUpdate(ctx, pgconv.PgUUID(lid))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, crmlead.ErrNotFound
			}
			return nil, fmt.Errorf("crm lead repo: lock by id: %w", err)
		}
		return rowToLead(row)
	}
	row, err := q.GetCrmLeadByID(ctx, pgconv.PgUUID(lid))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, crmlead.ErrNotFound
		}
		return nil, fmt.Errorf("crm lead repo: get by id: %w", err)
	}
	return rowToLead(row)
}

func insertLeadRow(ctx context.Context, q *db.Queries, l *crmlead.CrmLead) error {
	lid, err := uuid.Parse(l.ID().String())
	if err != nil {
		return fmt.Errorf("crm lead repo: parse id %q: %w", l.ID(), err)
	}
	tid, err := uuid.Parse(l.TenantID().String())
	if err != nil {
		return fmt.Errorf("crm lead repo: parse tenant id %q: %w", l.TenantID(), err)
	}
	extra, err := json.Marshal(l.Profile().Extra)
	if err != nil {
		return fmt.Errorf("crm lead repo: marshal extra_profile: %w", err)
	}
	p := l.Profile()
	return q.InsertCrmLead(ctx, db.InsertCrmLeadParams{
		ID:                      pgconv.PgUUID(lid),
		TenantID:                pgconv.PgUUID(tid),
		SourcePurchaseID:        uuidParamOpt(l.SourcePurchaseID()),
		SourcePlatformLeadID:    uuidParamOpt(l.SourcePlatformLeadID()),
		Stage:                   l.Stage().String(),
		Temperature:             l.Temperature().String(),
		ContactName:             p.ContactName,
		PhoneE164:               pgconv.ZeroToNil(p.PhoneE164),
		City:                    p.City,
		District:                p.District,
		StateCode:               pgconv.ZeroToNil(p.StateCode),
		Pincode:                 p.Pincode,
		BusinessType:            p.BusinessType.String(),
		MedicineSystem:          p.MedicineSystem.String(),
		OrderValue:              p.OrderValue.String(),
		BuyTimeline:             p.BuyTimeline.String(),
		HasDrugLicence:          p.HasDrugLicence,
		HasGst:                  p.HasGst,
		GstVerified:             p.GstVerified,
		ProductRanges:           notNilStrings(p.ProductRanges),
		DosageForms:             notNilStrings(p.DosageForms),
		ExtraProfile:            extra,
		AssigneeMembershipID:    uuidParamOpt(l.AssigneeMembershipID()),
		AssignedAt:              pgconv.PgTimestamp(l.AssignedAt()),
		ConvertedAt:             pgconv.PgTimestamp(l.ConvertedAt()),
		ConvertedByMembershipID: uuidParamOpt(l.ConvertedByMembershipID()),
		LostAt:                  pgconv.PgTimestamp(l.LostAt()),
		LostByMembershipID:      uuidParamOpt(l.LostByMembershipID()),
		LostReason:              l.LostReason(),
		CreatedAt:               pgconv.PgRequiredTimestamp(l.CreatedAt()),
		CreatedByMembershipID:   uuidParamOpt(l.CreatedByMembershipID()),
		AssignmentVersion:       l.AssignmentVersion(),
		Gstin:                   pgconv.ZeroToNil(p.GSTIN),
		AddressLine1:            pgconv.ZeroToNil(p.AddressLine1),
		AddressLine2:            pgconv.ZeroToNil(p.AddressLine2),
		DrugLicenceNumbers:      pgconv.ZeroToNil(p.DrugLicenceNumbers),
		ContactPerson:           pgconv.ZeroToNil(p.ContactPerson),
		ImportID:                uuidParamOpt(l.ImportID()),
		SourceKey:               pgconv.ZeroToNil(sourceKeyOf(l)),
		OperatorPersonID:        pgconv.PgUUIDOrNull(l.OperatorPersonID()),
	})
}

func persistLeadState(ctx context.Context, q *db.Queries, l *crmlead.CrmLead) error {
	lid, err := uuid.Parse(l.ID().String())
	if err != nil {
		return fmt.Errorf("crm lead repo: parse id %q: %w", l.ID(), err)
	}
	extra, err := json.Marshal(l.Profile().Extra)
	if err != nil {
		return fmt.Errorf("crm lead repo: marshal extra_profile: %w", err)
	}
	p := l.Profile()
	return q.UpdateCrmLead(ctx, db.UpdateCrmLeadParams{
		ID:                           pgconv.PgUUID(lid),
		Stage:                        l.Stage().String(),
		Temperature:                  l.Temperature().String(),
		AssigneeMembershipID:         uuidParamOpt(l.AssigneeMembershipID()),
		AssignedAt:                   pgconv.PgTimestamp(l.AssignedAt()),
		AssignmentVersion:            l.AssignmentVersion(),
		ConvertedAt:                  pgconv.PgTimestamp(l.ConvertedAt()),
		ConvertedByMembershipID:      uuidParamOpt(l.ConvertedByMembershipID()),
		LostAt:                       pgconv.PgTimestamp(l.LostAt()),
		LostByMembershipID:           uuidParamOpt(l.LostByMembershipID()),
		LostReason:                   l.LostReason(),
		ExtraProfile:                 extra,
		ContactName:                  p.ContactName,
		PhoneE164:                    pgconv.ZeroToNil(p.PhoneE164),
		City:                         p.City,
		District:                     p.District,
		StateCode:                    pgconv.ZeroToNil(p.StateCode),
		Pincode:                      p.Pincode,
		BusinessType:                 p.BusinessType.String(),
		MedicineSystem:               p.MedicineSystem.String(),
		OrderValue:                   p.OrderValue.String(),
		BuyTimeline:                  p.BuyTimeline.String(),
		HasDrugLicence:               p.HasDrugLicence,
		HasGst:                       p.HasGst,
		GstVerified:                  p.GstVerified,
		ProductRanges:                notNilStrings(p.ProductRanges),
		DosageForms:                  notNilStrings(p.DosageForms),
		ProfileUpdatedAt:             pgconv.PgTimestamp(l.ProfileUpdatedAt()),
		ProfileUpdatedByMembershipID: uuidParamOpt(l.ProfileUpdatedByMembershipID()),
		Gstin:                        pgconv.ZeroToNil(p.GSTIN),
		AddressLine1:                 pgconv.ZeroToNil(p.AddressLine1),
		AddressLine2:                 pgconv.ZeroToNil(p.AddressLine2),
		DrugLicenceNumbers:           pgconv.ZeroToNil(p.DrugLicenceNumbers),
		ContactPerson:                pgconv.ZeroToNil(p.ContactPerson),
		PendingOwnerMobile:           pgconv.ZeroToNil(l.PendingOwner().Mobile),
		PendingOwnerEmail:            pgconv.ZeroToNil(l.PendingOwner().Email),
	})
}

func drainLeadEvents(ctx context.Context, tx pgx.Tx, l *crmlead.CrmLead) error {
	return drainLeadsEvents(ctx, tx, l.TenantID(), []*crmlead.CrmLead{l})
}

// drainLeadsEvents writes the events the leads recorded to the outbox as one write: the Registered events of
// one source and import are one integration event, whatever the number of leads.
func drainLeadsEvents(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, ls []*crmlead.CrmLead) error {
	var asAny []any
	for _, l := range ls {
		for _, e := range l.PullEvents() {
			asAny = append(asAny, e)
		}
	}
	if len(asAny) == 0 {
		return nil
	}
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return fmt.Errorf("crm lead repo: parse tenant id %q: %w", tenantID, err)
	}
	mapped, err := mapDomainEvents(asAny)
	if err != nil {
		return fmt.Errorf("crm lead repo: map events: %w", err)
	}
	return writeOutboxEvents(ctx, tx, tid, mapped)
}

// deref is a nullable text column as the domain holds it: "" for NULL.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// rowToLead hydrates the aggregate from the sqlc row.
func rowToLead(row db.CrmCrmLead) (*crmlead.CrmLead, error) {
	extra := crmlead.ExtraProfile{}
	if len(row.ExtraProfile) > 0 {
		if err := json.Unmarshal(row.ExtraProfile, &extra); err != nil {
			return nil, fmt.Errorf("crm lead repo: decode extra_profile: %w", err)
		}
	}
	stage, err := crmlead.ParseStage(row.Stage)
	if err != nil {
		return nil, fmt.Errorf("crm lead repo: stored stage %q invalid: %w", row.Stage, err)
	}
	temp, err := crmlead.ParseTemperature(row.Temperature)
	if err != nil {
		return nil, fmt.Errorf("crm lead repo: stored temperature %q invalid: %w", row.Temperature, err)
	}
	return crmlead.UnmarshalFromDB(crmlead.Snapshot{
		ID:                   crmlead.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID:             tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		SourcePurchaseID:     uuidStringOrEmpty(row.SourcePurchaseID),
		SourcePlatformLeadID: uuidStringOrEmpty(row.SourcePlatformLeadID),
		Stage:                stage,
		Temperature:          temp,
		Profile: crmlead.Profile{
			ContactName:        row.ContactName,
			PhoneE164:          deref(row.PhoneE164),
			City:               row.City,
			District:           row.District,
			StateCode:          deref(row.StateCode),
			Pincode:            row.Pincode,
			BusinessType:       crmlead.BusinessType(row.BusinessType),
			MedicineSystem:     crmlead.MedicineSystem(row.MedicineSystem),
			OrderValue:         crmlead.OrderValue(row.OrderValue),
			BuyTimeline:        crmlead.BuyTimeline(row.BuyTimeline),
			HasDrugLicence:     row.HasDrugLicence,
			HasGst:             row.HasGst,
			GstVerified:        row.GstVerified,
			ProductRanges:      row.ProductRanges,
			DosageForms:        row.DosageForms,
			GSTIN:              deref(row.Gstin),
			AddressLine1:       deref(row.AddressLine1),
			AddressLine2:       deref(row.AddressLine2),
			DrugLicenceNumbers: deref(row.DrugLicenceNumbers),
			ContactPerson:      deref(row.ContactPerson),
			Extra:              extra,
		},
		AssigneeMembershipID:    uuidStringOrEmpty(row.AssigneeMembershipID),
		AssignedAt:              pgconv.TimeFromPg(row.AssignedAt),
		AssignmentVersion:       row.AssignmentVersion,
		ConvertedAt:             pgconv.TimeFromPg(row.ConvertedAt),
		ConvertedByMembershipID: uuidStringOrEmpty(row.ConvertedByMembershipID),
		LostAt:                  pgconv.TimeFromPg(row.LostAt),
		LostByMembershipID:      uuidStringOrEmpty(row.LostByMembershipID),
		LostReason:              row.LostReason,
		CreatedAt:               pgconv.TimeFromPg(row.CreatedAt),
		PendingOwner:            crmlead.OwnerKeys{Mobile: deref(row.PendingOwnerMobile), Email: deref(row.PendingOwnerEmail)},
		CreatedByMembershipID:   uuidStringOrEmpty(row.CreatedByMembershipID),
		Origin:                  originOf(row),
		OperatorPersonID:        pgconv.UUIDFromPg(row.OperatorPersonID),

		ProfileUpdatedAt:             pgconv.TimeFromPg(row.ProfileUpdatedAt),
		ProfileUpdatedByMembershipID: uuidStringOrEmpty(row.ProfileUpdatedByMembershipID),
	}), nil
}

// uuidParamOpt parses a string-form UUID into pgtype.UUID. Empty input
// maps to Valid=false (NULL). Returns the zero pgtype.UUID on parse
// failure too — the caller upstream is the domain factory that
// generates IDs via ids.NewV7, so a malformed string at this layer is
// adapter-side or a wire-decoded value that should already have failed
// in the HTTP DTO parse.
func uuidParamOpt(s string) pgtype.UUID {
	if s == "" {
		return pgtype.UUID{}
	}
	parsed, err := uuid.Parse(s)
	if err != nil {
		return pgtype.UUID{}
	}
	return pgconv.PgUUID(parsed)
}

// uuidArrayOpt is [uuidParamOpt] for a scope list: nil (unrestricted) is NULL, so the
// filter is off; any non-nil list, even an empty or unparseable one, is an array and
// matches only its members (never "no filter" by accident).
func uuidArrayOpt(ss []string) []pgtype.UUID {
	if ss == nil {
		return nil
	}
	out := make([]pgtype.UUID, 0, len(ss))
	for _, s := range ss {
		if u, err := uuid.Parse(s); err == nil {
			out = append(out, pgconv.PgUUID(u))
		}
	}
	return out
}

// uuidStringOrEmpty returns the string form of a pgtype.UUID, or "" if
// the column is NULL (Valid=false).
func uuidStringOrEmpty(p pgtype.UUID) string {
	if !p.Valid {
		return ""
	}
	return uuid.UUID(p.Bytes).String()
}

// notNilStrings is a text[] column's value: the columns are NOT NULL, and a nil slice binds as NULL.
func notNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// nullableTextArray returns the slice or nil if empty — sqlc treats
// nil as the "no filter" branch for the @> predicate.
func nullableTextArray(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

// stagesParam is the list's stage-in filter: nil (no narrowing) when empty.
func stagesParam(s []crmlead.Stage) []string {
	if len(s) == 0 {
		return nil
	}
	out := make([]string, len(s))
	for i, st := range s {
		out[i] = st.String()
	}
	return out
}

// nameQueryPattern wraps the caller-supplied name in `%pat%` so the
// ILIKE filter lights up the GIN trgm index. Empty / whitespace input
// returns nil (no filter).
func nameQueryPattern(raw string) *string {
	if raw == "" {
		return nil
	}
	p := "%" + raw + "%"
	return &p
}
