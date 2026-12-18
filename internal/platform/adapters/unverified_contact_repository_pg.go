package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// UnverifiedContactRepository is the pgx/sqlc implementation of
// [unverifiedcontact.Repository]. Platform-only table; every write runs under
// TxScopePlatform.
type UnverifiedContactRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewUnverifiedContactRepository wires the repository.
func NewUnverifiedContactRepository(pool *pgxpool.Pool, tx *pg.Transactor) *UnverifiedContactRepository {
	return &UnverifiedContactRepository{pool: pool, tx: tx, q: db.New(pool)}
}

// Add satisfies [unverifiedcontact.Repository]. Joins any UoW tx in ctx.
func (r *UnverifiedContactRepository) Add(ctx context.Context, c *unverifiedcontact.UnverifiedContact) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, c)
	}
	return r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, c)
	})
}

func (r *UnverifiedContactRepository) addOnTx(ctx context.Context, tx pgx.Tx, c *unverifiedcontact.UnverifiedContact) error {
	q := r.q.WithTx(tx)
	if err := insertUnverifiedContactRow(ctx, q, c); err != nil {
		return err
	}
	return drainContactEventsToOutbox(ctx, tx, c)
}

// UpdateByID satisfies [unverifiedcontact.Repository].
func (r *UnverifiedContactRepository) UpdateByID(
	ctx context.Context,
	id unverifiedcontact.ID,
	updateFn func(*unverifiedcontact.UnverifiedContact) (bool, error),
) error {
	run := func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		// The row is locked FOR UPDATE: the callback compares and claims on the contact as the lock sees it, and a writer that
		// read before another committed cannot overwrite what that one wrote.
		c, err := loadUnverifiedContactForUpdate(ctx, q, id)
		if err != nil {
			return err
		}
		shouldPersist, err := updateFn(c)
		if err != nil {
			return err
		}
		if !shouldPersist {
			return nil
		}
		if err := updateUnverifiedContactRow(ctx, q, c); err != nil {
			return err
		}
		return drainContactEventsToOutbox(ctx, tx, c)
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, run)
}

// GetByID satisfies [unverifiedcontact.Repository]. Honours any tx in ctx so
// a mutate-then-reload sequence in one UoW closure sees its own writes.
func (r *UnverifiedContactRepository) GetByID(ctx context.Context, id unverifiedcontact.ID) (*unverifiedcontact.UnverifiedContact, error) {
	q := r.q
	if tx, ok := pg.TxFromContext(ctx); ok {
		q = r.q.WithTx(tx)
	}
	return loadUnverifiedContact(ctx, q, id)
}

// ----- Mappers --------------------------------------------------------------

func loadUnverifiedContact(ctx context.Context, q *db.Queries, id unverifiedcontact.ID) (*unverifiedcontact.UnverifiedContact, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("unverified contact repo: parse id %q: %w", id, err)
	}
	row, err := q.GetUnverifiedContactByID(ctx, pgconv.PgUUID(uid))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, unverifiedcontact.ErrNotFound
		}
		return nil, fmt.Errorf("unverified contact repo: get: %w", err)
	}
	mark, err := doNotContactOf(ctx, q, row.MobileE164)
	if err != nil {
		return nil, err
	}
	return rowToUnverifiedContact(row, mark)
}

func insertUnverifiedContactRow(ctx context.Context, q *db.Queries, c *unverifiedcontact.UnverifiedContact) error {
	uid, err := uuid.Parse(c.ID().String())
	if err != nil {
		return fmt.Errorf("unverified contact repo: parse id: %w", err)
	}
	createdByID, err := uuid.Parse(c.CreatedByMembershipID().String())
	if err != nil {
		return fmt.Errorf("unverified contact repo: parse createdBy: %w", err)
	}
	f := c.Form()
	err = q.InsertUnverifiedContact(ctx, db.InsertUnverifiedContactParams{
		ID:                     pgconv.PgUUID(uid),
		State:                  c.State().String(),
		RejectionReason:        c.RejectionReason(),
		RejectionReasonCode:    string(c.RejectionReasonCode()),
		UploadID:               pgUUIDOptStr(c.UploadID()),
		BusyCallbackAt:         pgconv.PgTimestamp(c.BusyCallbackAt()),
		BusyCallbackEndAt:      pgconv.PgTimestamp(c.BusyCallbackEndAt()),
		PlatformLeadID:         pgUUIDOptStr(c.PlatformLeadID()),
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
		HasPan:                 f.HasPan(),
		PanNumber:              f.PanNumber(),
		BusinessType:           string(f.BusinessType()),
		MedicineSystem:         string(f.MedicineSystem()),
		ProductRanges:          orEmptyStrings(f.ProductRanges()),
		DosageForms:            orEmptyStrings(f.DosageForms()),
		OrderValue:             string(f.OrderValue()),
		BuyTimeline:            string(f.BuyTimeline()),
		CreatedAt:              pgconv.PgRequiredTimestamp(c.CreatedAt()),
		CreatedByMembershipID:  pgconv.PgUUID(createdByID),
		VerifiedAt:             pgconv.PgTimestamp(c.VerifiedAt()),
		VerifiedByMembershipID: pgUUIDOptStr(c.VerifiedByMembershipID().String()),
		RejectedAt:             pgconv.PgTimestamp(c.RejectedAt()),
		RejectedByMembershipID: pgUUIDOptStr(c.RejectedByMembershipID().String()),
	})
	if err != nil {
		return fmt.Errorf("unverified contact repo: insert: %w", err)
	}
	return nil
}

func updateUnverifiedContactRow(ctx context.Context, q *db.Queries, c *unverifiedcontact.UnverifiedContact) error {
	uid, err := uuid.Parse(c.ID().String())
	if err != nil {
		return fmt.Errorf("unverified contact repo: parse id: %w", err)
	}
	f := c.Form()
	err = q.UpdateUnverifiedContact(ctx, db.UpdateUnverifiedContactParams{
		ID:                     pgconv.PgUUID(uid),
		State:                  c.State().String(),
		RejectionReason:        c.RejectionReason(),
		RejectionReasonCode:    string(c.RejectionReasonCode()),
		BusyCallbackAt:         pgconv.PgTimestamp(c.BusyCallbackAt()),
		BusyCallbackEndAt:      pgconv.PgTimestamp(c.BusyCallbackEndAt()),
		PlatformLeadID:         pgUUIDOptStr(c.PlatformLeadID()),
		VerifiedAt:             pgconv.PgTimestamp(c.VerifiedAt()),
		VerifiedByMembershipID: pgUUIDOptStr(c.VerifiedByMembershipID().String()),
		RejectedAt:             pgconv.PgTimestamp(c.RejectedAt()),
		RejectedByMembershipID: pgUUIDOptStr(c.RejectedByMembershipID().String()),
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
		HasPan:                 f.HasPan(),
		PanNumber:              f.PanNumber(),
		BusinessType:           string(f.BusinessType()),
		MedicineSystem:         string(f.MedicineSystem()),
		ProductRanges:          orEmptyStrings(f.ProductRanges()),
		DosageForms:            orEmptyStrings(f.DosageForms()),
		OrderValue:             string(f.OrderValue()),
		BuyTimeline:            string(f.BuyTimeline()),
	})
	if err != nil {
		return fmt.Errorf("unverified contact repo: update: %w", err)
	}
	return nil
}

func rowToUnverifiedContact(row db.PlatformUnverifiedContact, mark unverifiedcontact.DoNotContact) (*unverifiedcontact.UnverifiedContact, error) {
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
	state := unverifiedcontact.State(row.State)
	if !state.IsValid() {
		return nil, fmt.Errorf("unverified contact repo: invalid state %q", row.State)
	}
	return unverifiedcontact.UnmarshalFromDB(unverifiedcontact.Snapshot{
		ID:                     unverifiedcontact.ID(pgconv.UUIDFromPg(row.ID).String()),
		Form:                   form,
		State:                  state,
		RejectionReason:        row.RejectionReason,
		RejectionReasonCode:    unverifiedcontact.ReasonCode(row.RejectionReasonCode),
		BusyCallbackAt:         pgconv.TimeFromPg(row.BusyCallbackAt),
		BusyCallbackEndAt:      pgconv.TimeFromPg(row.BusyCallbackEndAt),
		PlatformLeadID:         uuidStringIfValid(row.PlatformLeadID),
		CreatedAt:              pgconv.TimeFromPg(row.CreatedAt),
		CreatedByMembershipID:  unverifiedcontact.MembershipID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
		VerifiedAt:             pgconv.TimeFromPg(row.VerifiedAt),
		VerifiedByMembershipID: unverifiedcontact.MembershipID(uuidStringIfValid(row.VerifiedByMembershipID)),
		RejectedAt:             pgconv.TimeFromPg(row.RejectedAt),
		RejectedByMembershipID: unverifiedcontact.MembershipID(uuidStringIfValid(row.RejectedByMembershipID)),
		UploadID:               uuidStringIfValid(row.UploadID),
		DoNotContact:           mark,
	}), nil
}

// drainContactEventsToOutbox maps the aggregate's events and writes them to
// the outbox.
func drainContactEventsToOutbox(ctx context.Context, tx pgx.Tx, c *unverifiedcontact.UnverifiedContact) error {
	evs := c.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	// Platform-scoped: tenant_id = uuid.Nil on outbox rows.
	return drainEventsToOutbox(ctx, tx, uuid.Nil, asAny)
}

// pgUUIDOptStr wraps an optional string UUID into pgtype.UUID; empty or
// unparseable yields Valid=false.
func pgUUIDOptStr(s string) pgtype.UUID {
	if s == "" {
		return pgtype.UUID{}
	}
	id, err := uuid.Parse(s)
	if err != nil {
		// Caller guarantees UUID shape from domain types.
		return pgtype.UUID{}
	}
	return pgconv.PgUUID(id)
}

// uuidStringIfValid returns the string form of a pgtype.UUID, or "" if invalid.
func uuidStringIfValid(p pgtype.UUID) string {
	if !p.Valid {
		return ""
	}
	return uuid.UUID(p.Bytes).String()
}

// orEmptyStrings is the empty array for a form that carries none: the columns are NOT NULL, and a nil slice would be NULL.
func orEmptyStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// loadUnverifiedContactForUpdate row-locks the contact and hydrates it.
func loadUnverifiedContactForUpdate(ctx context.Context, q *db.Queries, id unverifiedcontact.ID) (*unverifiedcontact.UnverifiedContact, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("unverified contact repo: parse id %q: %w", id, err)
	}
	row, err := q.GetUnverifiedContactByIDForUpdate(ctx, pgconv.PgUUID(uid))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, unverifiedcontact.ErrNotFound
		}
		return nil, fmt.Errorf("unverified contact repo: get for update: %w", err)
	}
	// The number's lock, then the number's mark: a mark (which takes only the lock) waits for this transaction, so every guard the
	// callback runs reads the mark as it will stand when the write commits.
	if err := q.LockMobile(ctx, row.MobileE164); err != nil {
		return nil, fmt.Errorf("unverified contact repo: lock mobile: %w", err)
	}
	mark, err := doNotContactOf(ctx, q, row.MobileE164)
	if err != nil {
		return nil, err
	}
	return rowToUnverifiedContact(row, mark)
}

// doNotContactOf reads the register's entry of a number as the contact shows it: off at version 0 when the number was never marked.
func doNotContactOf(ctx context.Context, q *db.Queries, mobile string) (unverifiedcontact.DoNotContact, error) {
	rows, err := q.FindDoNotContactNumber(ctx, mobile)
	if err != nil {
		return unverifiedcontact.DoNotContact{}, fmt.Errorf("unverified contact repo: do not contact: %w", err)
	}
	if len(rows) == 0 { // a number never marked has no row
		return unverifiedcontact.DoNotContact{}, nil
	}
	return markOf(rows[0]), nil
}

// markOf maps a register row to the mark a contact shows.
func markOf(row db.PlatformDoNotContactNumber) unverifiedcontact.DoNotContact {
	return unverifiedcontact.DoNotContact{
		On: row.Marked, Reason: row.Reason, SetAt: pgconv.TimeFromPg(row.SetAt),
		SetBy: unverifiedcontact.MembershipID(uuidStringIfValid(row.SetBy)), Version: row.Version,
	}
}
