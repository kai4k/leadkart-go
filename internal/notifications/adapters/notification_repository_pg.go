// Package adapters holds the Notifications module's outbound adapters —
// the pgx/sqlc-backed repository. Tenant-scoped via TxScopeTenant; recipient
// isolation is applied in the query, not RLS.
package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/notifications/adapters/db"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// DedupWindow is the time-windowed dedup probe of the notices that may repeat later
// ([notification.RepeatsAfterTheWindow]): a sourced notification to the same recipient within this window of an
// existing one is suppressed (at-least-once replay safety). Every other sourced notice is held once by a unique index.
// Matches notificationtest.DedupWindow.
const DedupWindow = 5 * time.Minute

// NotificationRepository is the pgx/sqlc-backed [notification.Repository].
type NotificationRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewNotificationRepository constructs a NotificationRepository.
func NewNotificationRepository(pool *pgxpool.Pool, tx *pg.Transactor) *NotificationRepository {
	return &NotificationRepository{pool: pool, tx: tx, q: db.New(pool)}
}

// Compile-time interface conformance.
var _ notification.Repository = (*NotificationRepository)(nil)

// Add satisfies [notification.Repository]. Sourced notifications use the
// time-windowed dedup insert (→ ErrDuplicateInDedupWindow on suppression);
// manual ones use a plain insert. Joins the ambient UoW tx when present.
func (r *NotificationRepository) Add(ctx context.Context, n *notification.Notification) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, n)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(n.TenantID()), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, n)
	})
}

func (r *NotificationRepository) addOnTx(ctx context.Context, tx pgx.Tx, n *notification.Notification) error {
	q := r.q.WithTx(tx)
	id, err := uuid.Parse(n.ID().String())
	if err != nil {
		return fmt.Errorf("notification repo: parse id: %w", err)
	}
	tid, err := uuid.Parse(n.TenantID().String())
	if err != nil {
		return fmt.Errorf("notification repo: parse tenant id: %w", err)
	}
	rid, err := uuid.Parse(n.RecipientMembershipID().String())
	if err != nil {
		return fmt.Errorf("notification repo: parse recipient id: %w", err)
	}
	createdBy := membershipToPgUUID(n.CreatedByMembershipID())

	if n.SourceEntityID() != "" {
		start := db.InsertNotificationOnceParams{
			ID: pgconv.PgUUID(id), TenantID: pgconv.PgUUID(tid), RecipientMembershipID: pgconv.PgUUID(rid),
			Category: n.Category().String(), Title: n.Title(), Body: n.Body(), State: n.State().String(),
			SourceModule: n.SourceModule(), SourceEntityType: n.SourceEntityType(), SourceEntityID: n.SourceEntityID(),
			DeepLink: n.DeepLink(), CreatedByMembershipID: createdBy, CreatedAt: pgconv.PgRequiredTimestamp(n.CreatedAt()),
		}
		// A notice that may repeat later keeps the 5-minute window against a redelivery; every other one is once per
		// recipient and source id, held by uq_notifications_once_per_source, however late the redelivery comes.
		var rows int64
		var derr error
		if notification.RepeatsAfterTheWindow(n.SourceEntityType(), n.Category()) {
			rows, derr = q.InsertNotificationDeduped(ctx, withCutoff(start, n.CreatedAt().Add(-DedupWindow)))
		} else {
			rows, derr = q.InsertNotificationOnce(ctx, start)
		}
		if derr != nil {
			return fmt.Errorf("notification repo: deduped insert: %w", derr)
		}
		if rows == 0 {
			return notification.ErrDuplicateInDedupWindow
		}
		_ = n.PullEvents() // no integration events in v1 (real-time push is a follow-up)
		return nil
	}

	if ierr := q.InsertNotification(ctx, db.InsertNotificationParams{
		ID:                    pgconv.PgUUID(id),
		TenantID:              pgconv.PgUUID(tid),
		RecipientMembershipID: pgconv.PgUUID(rid),
		Category:              n.Category().String(),
		Title:                 n.Title(),
		Body:                  n.Body(),
		State:                 n.State().String(),
		SourceModule:          n.SourceModule(),
		SourceEntityType:      n.SourceEntityType(),
		SourceEntityID:        n.SourceEntityID(),
		DeepLink:              n.DeepLink(),
		CreatedByMembershipID: createdBy,
		CreatedAt:             pgconv.PgRequiredTimestamp(n.CreatedAt()),
	}); ierr != nil {
		return fmt.Errorf("notification repo: insert: %w", ierr)
	}
	_ = n.PullEvents()
	return nil
}

// GetByID satisfies [notification.Repository]. GUC bound from tenantID.
func (r *NotificationRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id notification.ID) (*notification.Notification, error) {
	var out *notification.Notification
	err := r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		got, err := loadNotification(ctx, r.q.WithTx(tx), tenantID, id)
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

// UpdateByID satisfies [notification.Repository]. Loads, mutates, persists the
// state transition. Joins the ambient UoW tx when present.
func (r *NotificationRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id notification.ID, mutator func(*notification.Notification) (bool, error)) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.updateOnTx(ctx, tx, tenantID, id, mutator)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return r.updateOnTx(ctx, tx, tenantID, id, mutator)
	})
}

func (r *NotificationRepository) updateOnTx(ctx context.Context, tx pgx.Tx, tenantID tenancy.ID, id notification.ID, mutator func(*notification.Notification) (bool, error)) error {
	q := r.q.WithTx(tx)
	n, err := loadNotification(ctx, q, tenantID, id)
	if err != nil {
		return err
	}
	commit, err := mutator(n)
	if err != nil {
		return err
	}
	if !commit {
		return nil
	}
	nid, err := uuid.Parse(n.ID().String())
	if err != nil {
		return fmt.Errorf("notification repo: parse id: %w", err)
	}
	if uerr := q.UpdateNotificationState(ctx, db.UpdateNotificationStateParams{
		ID:          pgconv.PgUUID(nid),
		State:       n.State().String(),
		ReadAt:      pgconv.PgTimestampPtr(n.ReadAt()),
		DismissedAt: pgconv.PgTimestampPtr(n.DismissedAt()),
	}); uerr != nil {
		return fmt.Errorf("notification repo: update state: %w", uerr)
	}
	_ = n.PullEvents()
	return nil
}

// ListPageForRecipient satisfies [notification.Repository]. Keyset on
// (created_at DESC, id DESC). GUC bound from tenantID.
func (r *NotificationRepository) ListPageForRecipient(ctx context.Context, tenantID tenancy.ID, recipient memberid.ID, filter notification.ListFilter, cursor pagination.Cursor, pageSize int) (pagination.Page[*notification.Notification], error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return pagination.Page[*notification.Notification]{}, fmt.Errorf("notification repo: parse tenant id: %w", err)
	}
	rid, err := uuid.Parse(recipient.String())
	if err != nil {
		return pagination.Page[*notification.Notification]{}, fmt.Errorf("notification repo: parse recipient id: %w", err)
	}

	cursorCreatedAt := pgconv.PgRequiredTimestamp(pagination.FirstPageSortValue())
	cursorID := pgconv.PgUUID(uuid.Max)
	if cursor.ID != "" {
		cursorCreatedAt = pgconv.PgRequiredTimestamp(cursor.SortValue)
		cid, perr := uuid.Parse(cursor.ID)
		if perr != nil {
			return pagination.Page[*notification.Notification]{}, fmt.Errorf("notification repo: parse cursor id: %w", perr)
		}
		cursorID = pgconv.PgUUID(cid)
	}

	var out []*notification.Notification
	//nolint:gosec // pageSize clamped to MaxPageSize by the caller
	limit := int32(pageSize + 1)
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		var (
			rows []db.NotificationsNotification
			qerr error
		)
		if filter.ShowsDismissed() {
			// the history view: every notification, dismissed ones included
			rows, qerr = q.ListNotificationsForRecipientPage(ctx, db.ListNotificationsForRecipientPageParams{
				TenantID: pgconv.PgUUID(tid), RecipientMembershipID: pgconv.PgUUID(rid),
				StateFilter: filter.State.String(), CategoryFilter: filter.Category.String(),
				CursorCreatedAt: cursorCreatedAt, CursorID: cursorID, Limit: limit,
			})
		} else {
			// the default inbox: the live ones, off the partial index that holds no dismissed row (GOR-I5)
			rows, qerr = q.ListLiveNotificationsForRecipientPage(ctx, db.ListLiveNotificationsForRecipientPageParams{
				TenantID: pgconv.PgUUID(tid), RecipientMembershipID: pgconv.PgUUID(rid),
				StateFilter: filter.State.String(), CategoryFilter: filter.Category.String(),
				CursorCreatedAt: cursorCreatedAt, CursorID: cursorID, Limit: limit,
			})
		}
		if qerr != nil {
			return fmt.Errorf("notification repo: list page: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, rowToNotification(row))
		}
		return nil
	})
	if err != nil {
		return pagination.Page[*notification.Notification]{}, err
	}
	page, err := pagination.BuildPage(out, pageSize, pagination.BindTenant(pagination.ListNotificationsInbox, tenantID), func(n *notification.Notification) pagination.Cursor {
		return pagination.Cursor{SortValue: n.CreatedAt(), ID: n.ID().String()}
	})
	if err != nil {
		return pagination.Page[*notification.Notification]{}, err
	}
	if page.Items == nil {
		page.Items = []*notification.Notification{}
	}
	return page, nil
}

// CountUnreadForRecipient satisfies [notification.Repository]. GUC bound from tenantID.
func (r *NotificationRepository) CountUnreadForRecipient(ctx context.Context, tenantID tenancy.ID, recipient memberid.ID) (int64, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return 0, fmt.Errorf("notification repo: parse tenant id: %w", err)
	}
	rid, err := uuid.Parse(recipient.String())
	if err != nil {
		return 0, fmt.Errorf("notification repo: parse recipient id: %w", err)
	}
	var n int64
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		got, qerr := r.q.WithTx(tx).CountUnreadForRecipient(ctx, db.CountUnreadForRecipientParams{
			TenantID:              pgconv.PgUUID(tid),
			RecipientMembershipID: pgconv.PgUUID(rid),
		})
		if qerr != nil {
			return fmt.Errorf("notification repo: count unread: %w", qerr)
		}
		n = got
		return nil
	})
	return n, err
}

// UpdateAllUnreadForRecipient satisfies [notification.Repository]. Bulk-flips
// unread → read. readAt is unix-nano (the canonical wire form for the bulk
// path); returns rows affected. GUC bound from tenantID.
func (r *NotificationRepository) UpdateAllUnreadForRecipient(ctx context.Context, tenantID tenancy.ID, recipient memberid.ID, readAt int64) (int64, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return 0, fmt.Errorf("notification repo: parse tenant id: %w", err)
	}
	rid, err := uuid.Parse(recipient.String())
	if err != nil {
		return 0, fmt.Errorf("notification repo: parse recipient id: %w", err)
	}
	run := func(ctx context.Context, tx pgx.Tx) (int64, error) {
		return r.q.WithTx(tx).MarkAllUnreadReadForRecipient(ctx, db.MarkAllUnreadReadForRecipientParams{
			TenantID:              pgconv.PgUUID(tid),
			RecipientMembershipID: pgconv.PgUUID(rid),
			ReadAt:                pgconv.PgRequiredTimestamp(time.Unix(0, readAt).UTC()),
		})
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	var affected int64
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		got, qerr := run(ctx, tx)
		if qerr != nil {
			return fmt.Errorf("notification repo: mark all read: %w", qerr)
		}
		affected = got
		return nil
	})
	return affected, err
}

// ----- Helpers ---------------------------------------------------------------

func loadNotification(ctx context.Context, q *db.Queries, tenantID tenancy.ID, id notification.ID) (*notification.Notification, error) {
	nid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("notification repo: parse id: %w", err)
	}
	row, err := q.GetNotificationByID(ctx, pgconv.PgUUID(nid))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, notification.ErrNotFound
		}
		return nil, fmt.Errorf("notification repo: get by id: %w", err)
	}
	n := rowToNotification(row)
	// RLS hides cross-tenant rows; the explicit check guards the join-ambient-tx
	// path where the GUC may differ from the requested tenant.
	if n.TenantID() != tenantID {
		return nil, notification.ErrNotFound
	}
	return n, nil
}

func rowToNotification(row db.NotificationsNotification) *notification.Notification {
	createdBy := memberid.ID("")
	if row.CreatedByMembershipID.Valid {
		createdBy = memberid.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String())
	}
	return notification.UnmarshalFromDB(notification.Snapshot{
		ID:                    notification.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID:              tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		RecipientMembershipID: memberid.ID(pgconv.UUIDFromPg(row.RecipientMembershipID).String()),
		Category:              notification.Category(row.Category),
		Title:                 row.Title,
		Body:                  row.Body,
		State:                 notification.State(row.State),
		SourceModule:          row.SourceModule,
		SourceEntityType:      row.SourceEntityType,
		SourceEntityID:        row.SourceEntityID,
		DeepLink:              row.DeepLink,
		CreatedByMembershipID: createdBy,
		CreatedAt:             pgconv.TimeFromPg(row.CreatedAt),
		ReadAt:                pgconv.TimePtrFromPg(row.ReadAt),
		DismissedAt:           pgconv.TimePtrFromPg(row.DismissedAt),
	})
}

// membershipToPgUUID maps an optional membership id to a nullable pg uuid —
// zero/empty (system/cron source) → NULL.
func membershipToPgUUID(m memberid.ID) pgtype.UUID {
	if m.String() == "" {
		return pgconv.PgUUIDOrNull(uuid.Nil)
	}
	parsed, err := uuid.Parse(m.String())
	if err != nil {
		return pgconv.PgUUIDOrNull(uuid.Nil)
	}
	return pgconv.PgUUIDOrNull(parsed)
}

// withCutoff is the once-only insert's arguments plus the dedup window's cutoff, for a notice that may repeat later.
func withCutoff(p db.InsertNotificationOnceParams, cutoff time.Time) db.InsertNotificationDedupedParams {
	return db.InsertNotificationDedupedParams{
		ID: p.ID, TenantID: p.TenantID, RecipientMembershipID: p.RecipientMembershipID, Category: p.Category,
		Title: p.Title, Body: p.Body, State: p.State, SourceModule: p.SourceModule, SourceEntityType: p.SourceEntityType,
		SourceEntityID: p.SourceEntityID, DeepLink: p.DeepLink, CreatedByMembershipID: p.CreatedByMembershipID,
		CreatedAt: p.CreatedAt, DedupCutoff: pgconv.PgRequiredTimestamp(cutoff),
	}
}

// UpdateByKeys satisfies [notification.Repository].
func (r *NotificationRepository) UpdateByKeys(ctx context.Context, tenantID tenancy.ID, member memberid.ID, c notification.Category, muted bool, at time.Time) error {
	return r.runInTxForMember(ctx, tenantID, member, func(ctx context.Context, q *db.Queries, tid, mid pgtype.UUID) error {
		if err := q.UpsertPreference(ctx, db.UpsertPreferenceParams{
			TenantID: tid, MembershipID: mid, Category: c.String(), Muted: muted, UpdatedAt: pgconv.PgRequiredTimestamp(at),
		}); err != nil {
			return fmt.Errorf("notification repo: set muted: %w", err)
		}
		return nil
	})
}

// ListMuted satisfies [notification.Repository].
func (r *NotificationRepository) ListMuted(ctx context.Context, tenantID tenancy.ID, member memberid.ID) ([]notification.Category, error) {
	var out []notification.Category
	err := r.runInTxForMember(ctx, tenantID, member, func(ctx context.Context, q *db.Queries, tid, mid pgtype.UUID) error {
		rows, err := q.ListMutedCategories(ctx, db.ListMutedCategoriesParams{TenantID: tid, MembershipID: mid})
		if err != nil {
			return fmt.Errorf("notification repo: list muted: %w", err)
		}
		for _, row := range rows {
			out = append(out, notification.Category(row))
		}
		return nil
	})
	return out, err
}

// runInTxForMember runs fn on the ambient tx, or on a tenant tx of its own.
func (r *NotificationRepository) runInTxForMember(ctx context.Context, tenantID tenancy.ID, member memberid.ID,
	fn func(context.Context, *db.Queries, pgtype.UUID, pgtype.UUID) error,
) error {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return fmt.Errorf("notification repo: parse tenant id: %w", err)
	}
	mid, err := uuid.Parse(member.String())
	if err != nil {
		return fmt.Errorf("notification repo: parse membership id: %w", err)
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, r.q.WithTx(tx), pgconv.PgUUID(tid), pgconv.PgUUID(mid))
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID, run)
}
