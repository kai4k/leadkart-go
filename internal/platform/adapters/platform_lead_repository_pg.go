package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// PlatformLeadRepository is the pgx/sqlc implementation of
// [platformlead.Repository].
type PlatformLeadRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewPlatformLeadRepository wires the repository.
func NewPlatformLeadRepository(pool *pgxpool.Pool, tx *pg.Transactor) *PlatformLeadRepository {
	return &PlatformLeadRepository{pool: pool, tx: tx, q: db.New(pool)}
}

// Add satisfies [platformlead.Repository].
func (r *PlatformLeadRepository) Add(ctx context.Context, l *platformlead.PlatformLead) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, l)
	}
	return r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, l)
	})
}

func (r *PlatformLeadRepository) addOnTx(ctx context.Context, tx pgx.Tx, l *platformlead.PlatformLead) error {
	q := r.q.WithTx(tx)
	if err := r.insertPlatformLeadRow(ctx, q, l); err != nil {
		return err
	}
	return drainPlatformLeadEventsToOutbox(ctx, tx, l)
}

// UpdateByID satisfies [platformlead.Repository].
func (r *PlatformLeadRepository) UpdateByID(
	ctx context.Context,
	id platformlead.ID,
	updateFn func(*platformlead.PlatformLead) (bool, error),
) error {
	run := func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		// Row-lock the lead and hydrate its purchases so the sale limit and one-purchase-per-company
		// are decided race-free under concurrent purchases (ADR 0065).
		l, err := loadPlatformLeadForUpdate(ctx, q, id)
		if err != nil {
			return err
		}
		shouldPersist, err := updateFn(l)
		if err != nil {
			return err
		}
		if !shouldPersist {
			return nil
		}
		if err := updatePlatformLeadRow(ctx, q, l); err != nil {
			return err
		}
		if err := writePurchases(ctx, q, l); err != nil {
			return err
		}
		return drainPlatformLeadEventsToOutbox(ctx, tx, l)
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, run)
}

// GetByID satisfies [platformlead.Repository].
func (r *PlatformLeadRepository) GetByID(ctx context.Context, id platformlead.ID) (*platformlead.PlatformLead, error) {
	q := r.q
	if tx, ok := pg.TxFromContext(ctx); ok {
		q = r.q.WithTx(tx)
	}
	return loadPlatformLead(ctx, q, id)
}

// ----- Mappers --------------------------------------------------------------

func loadPlatformLead(ctx context.Context, q *db.Queries, id platformlead.ID) (*platformlead.PlatformLead, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("platform lead repo: parse id %q: %w", id, err)
	}
	row, err := q.GetPlatformLeadByID(ctx, pgconv.PgUUID(uid))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, platformlead.ErrNotFound
		}
		return nil, fmt.Errorf("platform lead repo: get: %w", err)
	}
	// A plain read does not hydrate the purchases (a query concern; the purchase path locks and hydrates them).
	return rowToPlatformLead(row, nil), nil
}

// loadPlatformLeadForUpdate row-locks the lead and hydrates its purchases (every state), so the aggregate decides
// the sale limit and one live purchase per company on what it holds.
func loadPlatformLeadForUpdate(ctx context.Context, q *db.Queries, id platformlead.ID) (*platformlead.PlatformLead, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("platform lead repo: parse id %q: %w", id, err)
	}
	row, err := q.GetPlatformLeadByIDForUpdate(ctx, pgconv.PgUUID(uid))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, platformlead.ErrNotFound
		}
		return nil, fmt.Errorf("platform lead repo: get for update: %w", err)
	}
	rows, err := q.ListLeadPurchases(ctx, pgconv.PgUUID(uid))
	if err != nil {
		return nil, fmt.Errorf("platform lead repo: list purchases: %w", err)
	}
	purchases := make([]*platformlead.LeadPurchase, 0, len(rows))
	for _, p := range rows {
		purchases = append(purchases, purchaseFromRow(p))
	}
	rule, err := q.GetLeadDiscountRule(ctx)
	if err != nil {
		return nil, fmt.Errorf("platform lead repo: discount rule: %w", err)
	}
	l := rowToPlatformLead(db.GetPlatformLeadByIDRow(row), purchases)
	l.PriceBy(platformlead.VolumeDiscount{PerShareBps: int(rule.PerShareBps), CapBps: int(rule.CapBps)})
	return l, nil
}

func purchaseFromRow(p db.ListLeadPurchasesRow) *platformlead.LeadPurchase {
	var assignTo unverifiedcontact.MembershipID
	if p.AssignToMembershipID.Valid {
		assignTo = unverifiedcontact.MembershipID(pgconv.UUIDFromPg(p.AssignToMembershipID).String())
	}
	s := platformlead.PurchaseSnapshot{
		ID:                platformlead.PurchaseID(pgconv.UUIDFromPg(p.ID).String()),
		LeadID:            platformlead.ID(pgconv.UUIDFromPg(p.LeadID).String()),
		TenantID:          platformlead.TenantID(pgconv.UUIDFromPg(p.TenantID).String()),
		MembershipID:      unverifiedcontact.MembershipID(pgconv.UUIDFromPg(p.CreatedByMembershipID).String()),
		ListPricePaisa:    p.ListPricePaisa,
		AmountPaisa:       p.AmountPaisa,
		State:             platformlead.PurchaseState(p.State),
		FailureCode:       p.FailureCode,
		CrmLinkedExisting: p.CrmLinkedExisting,
		AssignTo:          assignTo,
		Version:           p.Version,
		PurchasedAt:       pgconv.TimeFromPg(p.PurchasedAt),
		RequestedAt:       pgconv.TimeFromPg(p.RequestedAt),
		ConfirmedAt:       pgconv.TimePtrFromPg(p.ConfirmedAt),
		FailedAt:          pgconv.TimePtrFromPg(p.FailedAt),
	}
	if p.CrmLeadID.Valid {
		s.CrmLeadID = pgconv.UUIDFromPg(p.CrmLeadID).String()
	}
	if p.PricingMode != nil {
		s.PricingMode = *p.PricingMode
	}
	return platformlead.PurchaseFromDB(s)
}

func (r *PlatformLeadRepository) insertPlatformLeadRow(ctx context.Context, q *db.Queries, l *platformlead.PlatformLead) error {
	id, err := uuid.Parse(l.ID().String())
	if err != nil {
		return fmt.Errorf("platform lead repo: parse id: %w", err)
	}
	srcID, err := uuid.Parse(l.SourceContactID().String())
	if err != nil {
		return fmt.Errorf("platform lead repo: parse source id: %w", err)
	}
	verifiedBy, err := uuid.Parse(l.VerifiedByMembershipID().String())
	if err != nil {
		return fmt.Errorf("platform lead repo: parse verified_by: %w", err)
	}
	consentAt, consentBy, err := consentColumns(l.Listing().Consent)
	if err != nil {
		return err
	}
	f, li := l.Form(), l.Listing()
	added, err := q.InsertPlatformLead(ctx, db.InsertPlatformLeadParams{
		ID:                     pgconv.PgUUID(id),
		SourceContactID:        pgconv.PgUUID(srcID),
		Tier:                   l.Tier().String(),
		SaleLimit:              int32(li.SaleLimit), //nolint:gosec // G115: validated 1.. at publish, a small bound
		ContactName:            f.ContactName(),
		MobileE164:             f.MobileE164(),
		Email:                  f.Email(),
		Pincode:                f.Pincode(),
		City:                   f.City(),
		District:               f.District(),
		StateGeo:               f.State(),
		Street:                 f.Street(),
		HasDrugLicence:         f.HasDrugLicence(),
		HasGst:                 f.HasGst(),
		GstNumber:              f.GstNumber(),
		GstVerified:            l.GstVerified(),
		HasPan:                 f.HasPan(),
		PanNumber:              f.PanNumber(),
		BusinessType:           string(f.BusinessType()),
		MedicineSystem:         string(f.MedicineSystem()),
		ProductRanges:          orEmptyStrings(f.ProductRanges()),
		DosageForms:            orEmptyStrings(f.DosageForms()),
		OrderValue:             string(f.OrderValue()),
		BuyTimeline:            string(f.BuyTimeline()),
		VerifiedAt:             pgconv.PgRequiredTimestamp(l.VerifiedAt()),
		VerifiedByMembershipID: pgconv.PgUUID(verifiedBy),
		CreatedAt:              pgconv.PgRequiredTimestamp(l.CreatedAt()),
		ListingState:           string(li.State),
		BasePricePaisa:         li.BasePricePaisa,
		PriceOverridePaisa:     li.PriceOverridePaisa,
		PurchaseCount:          int32(li.PurchaseCount), //nolint:gosec // G115: bounded by the sale limit
		CurrentPricePaisa:      li.CurrentPricePaisa,
		OrderValueRank:         int16(l.OrderValueRank()), //nolint:gosec // G115: 0..4
		LastVerifiedAt:         pgconv.PgRequiredTimestamp(li.LastVerifiedAt),
		VerifiedVia:            string(li.VerifiedVia),
		ConsentAt:              consentAt,
		ConsentAskedBy:         consentBy,
		PublicNote:             li.PublicNote,
		MaskedName:             platformlead.MaskName(f.ContactName()),
		MaskedPincode:          platformlead.MaskPincode(f.Pincode()),
		SearchTokens:           l.SearchTokens(),
		Version:                li.Version,
		DncVersion:             li.DoNotContactVersion,
		DncOn:                  li.DoNotContactOn,
	})
	if err != nil {
		return fmt.Errorf("platform lead repo: insert: %w", err)
	}
	if added == 0 {
		return platformlead.ErrExists
	}
	return nil
}

func consentColumns(c *platformlead.Consent) (pgtype.Timestamptz, pgtype.UUID, error) {
	if c == nil {
		return pgtype.Timestamptz{}, pgtype.UUID{}, nil
	}
	by, err := uuid.Parse(c.AskedBy.String())
	if err != nil {
		return pgtype.Timestamptz{}, pgtype.UUID{}, fmt.Errorf("platform lead repo: parse consent asked by: %w", err)
	}
	return pgconv.PgRequiredTimestamp(c.At), pgconv.PgUUID(by), nil
}

// updatePlatformLeadRow persists every mutable column of the lead row: the listing facts, the slots held and the GST
// check. The version moves with each write; a purchase's own row is written by writePurchases.
func updatePlatformLeadRow(ctx context.Context, q *db.Queries, l *platformlead.PlatformLead) error {
	id, err := uuid.Parse(l.ID().String())
	if err != nil {
		return fmt.Errorf("platform lead repo: parse id: %w", err)
	}
	li := l.Listing()
	consentAt, consentBy, err := consentColumns(li.Consent)
	if err != nil {
		return err
	}
	err = q.UpdatePlatformLeadListing(ctx, db.UpdatePlatformLeadListingParams{
		ID:                 pgconv.PgUUID(id),
		Tier:               l.Tier().String(),
		SaleLimit:          int32(li.SaleLimit), //nolint:gosec // G115: a small positive bound
		GstVerified:        l.GstVerified(),
		ListingState:       string(li.State),
		BasePricePaisa:     li.BasePricePaisa,
		PriceOverridePaisa: li.PriceOverridePaisa,
		PurchaseCount:      int32(li.PurchaseCount), //nolint:gosec // G115: bounded by the sale limit
		CurrentPricePaisa:  li.CurrentPricePaisa,
		LastVerifiedAt:     pgconv.PgRequiredTimestamp(li.LastVerifiedAt),
		VerifiedVia:        string(li.VerifiedVia),
		ConsentAt:          consentAt,
		ConsentAskedBy:     consentBy,
		PublicNote:         li.PublicNote,
		UnlistedReason:     li.UnlistedReason,
		SearchTokens:       l.SearchTokens(),
		Version:            li.Version,
		DncVersion:         li.DoNotContactVersion,
		DncOn:              li.DoNotContactOn,
	})
	if err != nil {
		return fmt.Errorf("platform lead repo: update: %w", err)
	}
	return nil
}

// writePurchases INSERTs the purchases requested this session (always pending: a request that is answered in the same
// session is settled by the UPDATE after it) and UPDATEs those confirmed or failed. A unique
// violation (a concurrent live purchase by the same company: the lock makes it impossible, the index is the net)
// maps to [platformlead.ErrAlreadyOwned].
func writePurchases(ctx context.Context, q *db.Queries, l *platformlead.PlatformLead) error {
	for _, p := range l.PullNewPurchases() {
		s := p.Snapshot()
		pid, leadID, tenantID, membershipID, err := purchaseUUIDs(s)
		if err != nil {
			return err
		}
		assignee, err := optionalUUID("assignee membership id", s.AssignTo.String())
		if err != nil {
			return err
		}
		err = q.InsertLeadPurchase(ctx, db.InsertLeadPurchaseParams{
			ID: pgconv.PgUUID(pid), LeadID: pgconv.PgUUID(leadID), TenantID: pgconv.PgUUID(tenantID),
			CreatedByMembershipID: pgconv.PgUUID(membershipID), PurchasedAt: pgconv.PgRequiredTimestamp(s.PurchasedAt),
			State: string(platformlead.PurchasePending), ListPricePaisa: s.ListPricePaisa,
			AssignToMembershipID: assignee,
		})
		if err != nil {
			if isUniqueViolation(err) {
				return platformlead.ErrAlreadyOwned
			}
			return fmt.Errorf("platform lead repo: insert purchase: %w", err)
		}
	}
	for _, p := range l.PullChangedPurchases() {
		s := p.Snapshot()
		pid, err := uuid.Parse(s.ID.String())
		if err != nil {
			return fmt.Errorf("platform lead repo: parse purchase id: %w", err)
		}
		var mode *string
		if s.PricingMode != "" {
			mode = &s.PricingMode
		}
		var crmLeadPg pgtype.UUID
		if s.CrmLeadID != "" {
			cid, err := uuid.Parse(s.CrmLeadID)
			if err != nil {
				return fmt.Errorf("platform lead repo: parse crm lead id: %w", err)
			}
			crmLeadPg = pgconv.PgUUID(cid)
		}
		err = q.UpdateLeadPurchase(ctx, db.UpdateLeadPurchaseParams{
			ID: pgconv.PgUUID(pid), State: string(s.State), PricingMode: mode, AmountPaisa: s.AmountPaisa,
			FailureCode: s.FailureCode, ConfirmedAt: pgconv.PgTimestampPtr(s.ConfirmedAt), FailedAt: pgconv.PgTimestampPtr(s.FailedAt),
			RequestedAt: pgconv.PgRequiredTimestamp(s.RequestedAt),
			CrmLeadID:   crmLeadPg, CrmLinkedExisting: s.CrmLinkedExisting,
		})
		if err != nil {
			return fmt.Errorf("platform lead repo: update purchase: %w", err)
		}
	}
	return nil
}

func purchaseUUIDs(s platformlead.PurchaseSnapshot) (pid, leadID, tenantID, membershipID uuid.UUID, err error) {
	for _, f := range []struct {
		what string
		raw  string
		out  *uuid.UUID
	}{
		{"purchase id", s.ID.String(), &pid}, {"lead id", s.LeadID.String(), &leadID},
		{"tenant id", s.TenantID.String(), &tenantID}, {"membership id", s.MembershipID.String(), &membershipID},
	} {
		if *f.out, err = uuid.Parse(f.raw); err != nil {
			return pid, leadID, tenantID, membershipID, fmt.Errorf("platform lead repo: parse %s: %w", f.what, err)
		}
	}
	return pid, leadID, tenantID, membershipID, nil
}

// isUniqueViolation reports whether err is a Postgres 23505 unique-violation.
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	return pgErr.Code == pg.SQLStateUniqueViolation
}

func rowToPlatformLead(row db.GetPlatformLeadByIDRow, purchases []*platformlead.LeadPurchase) *platformlead.PlatformLead {
	form := leadform.UnmarshalFromDB(leadform.Input{
		ContactName:    row.ContactName,
		MobileE164:     row.MobileE164,
		Email:          row.Email,
		Pincode:        row.Pincode,
		City:           row.City,
		District:       row.District,
		State:          row.StateGeo,
		Street:         row.Street,
		HasDrugLicence: row.HasDrugLicence,
		HasGst:         row.HasGst,
		GstNumber:      row.GstNumber,
		HasPan:         row.HasPan,
		PanNumber:      row.PanNumber,
		BusinessType:   leadform.BusinessType(row.BusinessType),
		MedicineSystem: leadform.MedicineSystem(row.MedicineSystem),
		ProductRanges:  row.ProductRanges,
		DosageForms:    row.DosageForms,
		OrderValue:     leadform.OrderValue(row.OrderValue),
		BuyTimeline:    leadform.BuyTimeline(row.BuyTimeline),
	})
	var consent *platformlead.Consent
	if row.ConsentAt.Valid {
		consent = &platformlead.Consent{
			AskedBy: unverifiedcontact.MembershipID(pgconv.UUIDFromPg(row.ConsentAskedBy).String()),
			At:      pgconv.TimeFromPg(row.ConsentAt),
		}
	}
	return platformlead.UnmarshalFromDB(platformlead.Snapshot{
		ID:              platformlead.ID(pgconv.UUIDFromPg(row.ID).String()),
		SourceContactID: unverifiedcontact.ID(pgconv.UUIDFromPg(row.SourceContactID).String()),
		Form:            form,
		GstVerified:     row.GstVerified,
		Tier:            platformlead.Tier(row.Tier),
		Listing: platformlead.ListingSnapshot{
			State: platformlead.ListingState(row.ListingState), SaleLimit: int(row.SaleLimit), BasePricePaisa: row.BasePricePaisa,
			PriceOverridePaisa: row.PriceOverridePaisa, PurchaseCount: int(row.PurchaseCount), CurrentPricePaisa: row.CurrentPricePaisa,
			VerifiedVia: platformlead.VerifiedVia(row.VerifiedVia), LastVerifiedAt: pgconv.TimeFromPg(row.LastVerifiedAt),
			Consent: consent, PublicNote: row.PublicNote, UnlistedReason: row.UnlistedReason, Version: row.Version,
			DoNotContactVersion: row.DncVersion, DoNotContactOn: row.DncOn,
		},
		Purchases:              purchases,
		VerifiedAt:             pgconv.TimeFromPg(row.VerifiedAt),
		VerifiedByMembershipID: unverifiedcontact.MembershipID(pgconv.UUIDFromPg(row.VerifiedByMembershipID).String()),
		CreatedAt:              pgconv.TimeFromPg(row.CreatedAt),
	})
}

func drainPlatformLeadEventsToOutbox(ctx context.Context, tx pgx.Tx, l *platformlead.PlatformLead) error {
	evs := l.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	// A purchase's request, its failure and a listing change are mapped to their integration events here; the
	// verified and confirmed events are suppressed by the mapper (the handler emits those with the snapshot).
	return drainEventsToOutbox(ctx, tx, uuid.Nil, asAny)
}

// nilIfEmptySlice returns nil for an empty slice so the GIN-overlap param
// maps to SQL NULL (don't filter).
func nilIfEmptySlice(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

// LeadIDsByMobile answers the ids of every lead that holds the number, oldest first: the leads that follow the number's
// do-not-contact mark. It reads in its own platform transaction (the policy hides a lead nobody bought from any other scope).
func (r *PlatformLeadRepository) LeadIDsByMobile(ctx context.Context, mobile string) ([]platformlead.ID, error) {
	var out []platformlead.ID
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListLeadIDsByMobile(ctx, mobile)
		if err != nil {
			return err
		}
		for _, id := range rows {
			out = append(out, platformlead.ID(uuidStringIfValid(id)))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("platform lead repo: lead ids by mobile: %w", err)
	}
	return out, nil
}

// LeadIDByPurchase answers the lead a purchase is of, or [platformlead.ErrNotFound]: how a CRM event that names only the purchase
// finds its lead. It reads in its own platform transaction.
func (r *PlatformLeadRepository) LeadIDByPurchase(ctx context.Context, id platformlead.PurchaseID) (platformlead.ID, error) {
	pid, err := uuid.Parse(id.String())
	if err != nil {
		return "", platformlead.ErrNotFound
	}
	var out platformlead.ID
	err = r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		lead, err := r.q.WithTx(tx).GetLeadIDByPurchase(ctx, pgconv.PgUUID(pid))
		if err != nil {
			return err
		}
		out = platformlead.ID(uuidStringIfValid(lead))
		return nil
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", platformlead.ErrNotFound
	case err != nil:
		return "", fmt.Errorf("platform lead repo: lead by purchase: %w", err)
	}
	return out, nil
}

// optionalUUID is a UUID column's value for a possibly empty id: empty is NULL.
func optionalUUID(what, s string) (pgtype.UUID, error) {
	if s == "" {
		return pgtype.UUID{}, nil
	}
	id, err := uuid.Parse(s)
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("platform lead repo: parse %s: %w", what, err)
	}
	return pgconv.PgUUID(id), nil
}

// CountStalledPurchases is the purchase saga's waits for the leadkart.saga.stalled gauge: purchases pending since
// before cutoff, across every company (platform scope).
func (r *PlatformLeadRepository) CountStalledPurchases(ctx context.Context, cutoff time.Time) (n int64, err error) {
	err = r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		n, err = r.q.WithTx(tx).CountStalledLeadPurchases(ctx, pgconv.PgRequiredTimestamp(cutoff))
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("platform lead repo: count stalled purchases: %w", err)
	}
	return n, nil
}
