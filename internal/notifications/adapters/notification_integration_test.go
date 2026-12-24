//go:build integration

// arch-test:no-timeout-needed — per-test clone database; each case is a handful
// of short tenant-scoped txs on one or two notification rows.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/notifications/adapters"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

func newNotificationRepo(t *testing.T) *adapters.NotificationRepository {
	t.Helper()
	pool := repoFixture(t)
	return adapters.NewNotificationRepository(pool, pg.NewTransactor(pool))
}

func sourcedNotification(t *testing.T, tid tenancy.ID, recipient memberid.ID, createdBy memberid.ID, at time.Time) *notification.Notification {
	t.Helper()
	n, err := notification.New(notification.NewInput{
		ID:                    notification.ID(uuid.NewString()),
		TenantID:              tid,
		RecipientMembershipID: recipient,
		Category:              notification.CategoryOrderConfirmed,
		Title:                 "Order confirmed",
		Body:                  "Your order is set",
		SourceModule:          "orders",
		SourceEntityType:      "order",
		SourceEntityID:        uuid.NewString(),
		DeepLink:              "/orders/x",
		CreatedByMembershipID: createdBy,
		Now:                   at,
	})
	require.NoError(t, err)
	return n
}

// TestNotificationRepository_EveryCategoryIsStored pins the closed catalogue against the database:
// every category of notification.Category is accepted by notifications_category_check after the last
// migration. Several branches each re-create that CHECK with their own additions; the migrations that
// run last must hold the union (integration 2026-11-30).
func TestNotificationRepository_EveryCategoryIsStored(t *testing.T) {
	t.Parallel()
	repo := newNotificationRepo(t)
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	ctx := tenantCtx(t, tid)
	for _, c := range []notification.Category{
		notification.CategoryLeadAssigned, notification.CategoryLeadConverted, notification.CategoryOrderConfirmed,
		notification.CategoryOrderDelivered, notification.CategoryWorkItemAssigned, notification.CategoryWorkItemOverdue,
		notification.CategoryStockExpiring, notification.CategoryStockBelowReorder, notification.CategoryReminder,
		notification.CategoryMemberHandover, notification.CategoryTargetSet,
		notification.CategoryApprovalRequested, notification.CategoryApprovalDecided,
		notification.CategoryInvoiceDueSoon, notification.CategoryInvoiceOverdue, notification.CategoryChequeBounced,
		notification.CategoryPurchaseOrderOverdue, notification.CategoryPurchaseBillDue, notification.CategoryPurchaseJobWorkReturnDue,
		notification.CategoryEmailChange, notification.CategoryMembersAdded, notification.CategoryMemberSignedInElsewhere, notification.CategoryExport,
	} {
		require.True(t, c.IsValid(), "%s is in the domain's catalogue", c)
		n, err := notification.New(notification.NewInput{
			ID: notification.ID(uuid.NewString()), TenantID: tid, RecipientMembershipID: memberid.ID(uuid.NewString()),
			Category: c, Title: string(c), SourceModule: "test", SourceEntityType: string(c), SourceEntityID: uuid.NewString(),
			Now: fixedNow,
		})
		require.NoError(t, err)
		require.NoError(t, repo.Add(ctx, n), "the database accepts category %s", c)
	}
}

// TestNotificationRepository_RoundTripAndInbox pins Add → GetByID field survival
// (incl. nullable created_by mapping), the recipient inbox list, and unread count.
func TestNotificationRepository_RoundTripAndInbox(t *testing.T) {
	t.Parallel()
	repo := newNotificationRepo(t)
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	ctx := tenantCtx(t, tid)
	recipient := memberid.ID(uuid.NewString())
	createdBy := memberid.ID(uuid.NewString())

	n := sourcedNotification(t, tid, recipient, createdBy, fixedNow)
	require.NoError(t, repo.Add(ctx, n))

	got, err := repo.GetByID(ctx, tid, n.ID())
	require.NoError(t, err)
	require.Equal(t, notification.StateUnread, got.State())
	require.Equal(t, notification.CategoryOrderConfirmed, got.Category())
	require.Equal(t, "Order confirmed", got.Title())
	require.Equal(t, createdBy, got.CreatedByMembershipID())

	page, err := repo.ListPageForRecipient(ctx, tid, recipient, notification.ListFilter{}, pagination.Cursor{}, 50)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)

	count, err := repo.CountUnreadForRecipient(ctx, tid, recipient)
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
}

// INB-C1: the inbox statement leaves the dismissed notifications out unless the filter shows them.
func TestNotificationRepository_InboxLeavesDismissedOutByDefault(t *testing.T) {
	t.Parallel()
	repo := newNotificationRepo(t)
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	ctx := tenantCtx(t, tid)
	recipient := memberid.ID(uuid.NewString())
	live := sourcedNotification(t, tid, recipient, memberid.ID(""), fixedNow)
	gone := sourcedNotification(t, tid, recipient, memberid.ID(""), fixedNow.Add(time.Minute))
	require.NoError(t, repo.Add(ctx, live))
	require.NoError(t, repo.Add(ctx, gone))
	require.NoError(t, repo.UpdateByID(ctx, tid, gone.ID(), func(n *notification.Notification) (bool, error) {
		return true, n.Dismiss(fixedNow.Add(2 * time.Minute))
	}))
	for name, tc := range map[string]struct {
		filter notification.ListFilter
		want   []notification.ID
	}{
		"default: the live one":        {notification.ListFilter{}, []notification.ID{live.ID()}},
		"include dismissed: both":      {notification.ListFilter{IncludeDismissed: true}, []notification.ID{gone.ID(), live.ID()}},
		"the dismissed state: only it": {notification.ListFilter{State: notification.StateDismissed}, []notification.ID{gone.ID()}},
	} {
		page, err := repo.ListPageForRecipient(ctx, tid, recipient, tc.filter, pagination.Cursor{}, 50)
		require.NoError(t, err, name)
		got := make([]notification.ID, 0, len(page.Items))
		for _, n := range page.Items {
			got = append(got, n.ID())
		}
		require.Equal(t, tc.want, got, name)
	}
}

// TestNotificationRepository_NullCreatedByRoundTrips pins the system/cron path:
// a notification with no human creator stores + reloads created_by as zero.
func TestNotificationRepository_NullCreatedByRoundTrips(t *testing.T) {
	t.Parallel()
	repo := newNotificationRepo(t)
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	ctx := tenantCtx(t, tid)
	recipient := memberid.ID(uuid.NewString())

	n := sourcedNotification(t, tid, recipient, memberid.ID(""), fixedNow)
	require.NoError(t, repo.Add(ctx, n))

	got, err := repo.GetByID(ctx, tid, n.ID())
	require.NoError(t, err)
	require.Equal(t, memberid.ID(""), got.CreatedByMembershipID(), "nil created_by must round-trip as zero")
}

// TestNotificationRepository_DedupWindowSuppressesReplay pins the at-least-once
// safety: a second sourced Add for the same (recipient, source, category) inside
// the window is rejected with ErrDuplicateInDedupWindow.
func TestNotificationRepository_DedupWindowSuppressesReplay(t *testing.T) {
	t.Parallel()
	repo := newNotificationRepo(t)
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	ctx := tenantCtx(t, tid)
	recipient := memberid.ID(uuid.NewString())

	first, err := notification.New(notification.NewInput{
		ID: notification.ID(uuid.NewString()), TenantID: tid, RecipientMembershipID: recipient,
		Category: notification.CategoryLeadAssigned, Title: "Lead assigned",
		SourceModule: "crm", SourceEntityType: "lead", SourceEntityID: "lead-123",
		Now: fixedNow,
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(ctx, first))

	// Same source + recipient + category, 1 minute later (inside 5-min window).
	dup, err := notification.New(notification.NewInput{
		ID: notification.ID(uuid.NewString()), TenantID: tid, RecipientMembershipID: recipient,
		Category: notification.CategoryLeadAssigned, Title: "Lead assigned (replay)",
		SourceModule: "crm", SourceEntityType: "lead", SourceEntityID: "lead-123",
		Now: fixedNow.Add(1 * time.Minute),
	})
	require.NoError(t, err)
	require.ErrorIs(t, repo.Add(ctx, dup), notification.ErrDuplicateInDedupWindow)

	count, err := repo.CountUnreadForRecipient(ctx, tid, recipient)
	require.NoError(t, err)
	require.Equal(t, int64(1), count, "replay must not create a second row")
}

// TestNotificationRepository_MarkReadAndMarkAll pins the state transitions:
// UpdateByID flips one to read; UpdateAllUnreadForRecipient bulk-clears.
func TestNotificationRepository_MarkReadAndMarkAll(t *testing.T) {
	t.Parallel()
	repo := newNotificationRepo(t)
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	ctx := tenantCtx(t, tid)
	recipient := memberid.ID(uuid.NewString())

	one := sourcedNotification(t, tid, recipient, memberid.ID(""), fixedNow)
	two := sourcedNotification(t, tid, recipient, memberid.ID(""), fixedNow.Add(time.Minute))
	require.NoError(t, repo.Add(ctx, one))
	require.NoError(t, repo.Add(ctx, two))

	require.NoError(t, repo.UpdateByID(ctx, tid, one.ID(), func(n *notification.Notification) (bool, error) {
		return true, n.MarkRead(fixedNow.Add(2 * time.Minute))
	}))
	got, err := repo.GetByID(ctx, tid, one.ID())
	require.NoError(t, err)
	require.Equal(t, notification.StateRead, got.State())
	require.NotNil(t, got.ReadAt())

	affected, err := repo.UpdateAllUnreadForRecipient(ctx, tid, recipient, fixedNow.Add(3*time.Minute).UnixNano())
	require.NoError(t, err)
	require.Equal(t, int64(1), affected, "only the remaining unread one flips")

	count, err := repo.CountUnreadForRecipient(ctx, tid, recipient)
	require.NoError(t, err)
	require.Zero(t, count)
}

// TestNotificationRepository_ReadAllIsMarkReadOnEveryRow is the parity proof for the set-based
// read-all (the named UpdateAllUnreadForRecipient exception of the repository grammar): on every
// notification of the recipient, the statement leaves exactly what the aggregate's MarkRead would
// (unread → read at the given time; read keeps its read_at; dismissed refuses and is unchanged), it
// counts only the rows MarkRead changes, and it leaves another recipient's notifications alone.
func TestNotificationRepository_ReadAllIsMarkReadOnEveryRow(t *testing.T) {
	t.Parallel()
	repo := newNotificationRepo(t)
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	ctx := tenantCtx(t, tid)
	recipient, other := memberid.ID(uuid.NewString()), memberid.ID(uuid.NewString())

	var mine []notification.ID
	for i := range 4 {
		n := sourcedNotification(t, tid, recipient, memberid.ID(""), fixedNow.Add(time.Duration(i)*time.Minute))
		require.NoError(t, repo.Add(ctx, n))
		mine = append(mine, n.ID())
	}
	theirs := sourcedNotification(t, tid, other, memberid.ID(""), fixedNow)
	require.NoError(t, repo.Add(ctx, theirs))
	// mine[0], mine[1] stay unread; mine[2] is read earlier; mine[3] is dismissed.
	require.NoError(t, repo.UpdateByID(ctx, tid, mine[2], func(n *notification.Notification) (bool, error) {
		return true, n.MarkRead(fixedNow.Add(10 * time.Minute))
	}))
	require.NoError(t, repo.UpdateByID(ctx, tid, mine[3], func(n *notification.Notification) (bool, error) {
		return true, n.Dismiss(fixedNow.Add(11 * time.Minute))
	}))

	readAt := fixedNow.Add(20 * time.Minute)
	want := map[notification.ID]*notification.Notification{}
	var changed int64
	for _, id := range mine {
		n, err := repo.GetByID(ctx, tid, id)
		require.NoError(t, err)
		before := n.State()
		// The aggregate's rule: a dismissed notification refuses and stays as it was.
		if err := n.MarkRead(readAt); err != nil {
			require.ErrorIs(t, err, notification.ErrInvalidTransition)
			require.Equal(t, notification.StateDismissed, before)
		}
		if n.State() != before {
			changed++
		}
		want[id] = n
	}

	affected, err := repo.UpdateAllUnreadForRecipient(ctx, tid, recipient, readAt.UnixNano())
	require.NoError(t, err)
	require.Equal(t, changed, affected, "read-all counts exactly the rows MarkRead changes")
	for _, id := range mine {
		got, err := repo.GetByID(ctx, tid, id)
		require.NoError(t, err)
		require.Equal(t, want[id].State(), got.State(), "state of %s", id)
		require.Equal(t, want[id].ReadAt() == nil, got.ReadAt() == nil, "read_at presence of %s", id)
		if got.ReadAt() != nil {
			require.True(t, want[id].ReadAt().Equal(*got.ReadAt()), "read_at of %s: %v, MarkRead gives %v", id, *got.ReadAt(), *want[id].ReadAt())
		}
	}
	got, err := repo.GetByID(ctx, tid, theirs.ID())
	require.NoError(t, err)
	require.Equal(t, notification.StateUnread, got.State(), "another recipient's notification is not read")
}

// A due-reminder notice is one per recipient and source id, however late it is delivered again (a worker that died
// before the router recorded the message, redelivered a day later): the unique index holds it, not the window. A lead
// assigned to the same member again a day later is a new notice: that source keeps the window.
func TestNotificationRepository_OneNoticePerSourceHoldsPastTheWindow(t *testing.T) {
	t.Parallel()
	repo := newNotificationRepo(t)
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	ctx := tenantCtx(t, tid)
	recipient := memberid.ID(uuid.NewString())
	mk := func(category notification.Category, typ, id string, at time.Time) *notification.Notification {
		n, err := notification.New(notification.NewInput{
			ID: notification.ID(uuid.NewString()), TenantID: tid, RecipientMembershipID: recipient, Category: category,
			Title: "t", SourceModule: "crm", SourceEntityType: typ, SourceEntityID: id, Now: at,
		})
		require.NoError(t, err)
		return n
	}
	require.NoError(t, repo.Add(ctx, mk(notification.CategoryReminder, "reminder", "lead:rem:1000", fixedNow)))
	require.ErrorIs(t, repo.Add(ctx, mk(notification.CategoryReminder, "reminder", "lead:rem:1000", fixedNow.Add(24*time.Hour))),
		notification.ErrDuplicateInDedupWindow, "a day later, the same due time: the same notice")
	require.NoError(t, repo.Add(ctx, mk(notification.CategoryReminder, "reminder", "lead:rem:2000", fixedNow.Add(24*time.Hour))),
		"a rescheduled reminder has a new due time and may notify again")

	require.NoError(t, repo.Add(ctx, mk(notification.CategoryLeadAssigned, "lead", "lead-9", fixedNow)))
	require.NoError(t, repo.Add(ctx, mk(notification.CategoryLeadAssigned, "lead", "lead-9", fixedNow.Add(24*time.Hour))),
		"the same lead assigned to the same member a day later is a new notice")
}

// Fix wave 2 F4: the unique index uq_notifications_once_per_source and notification.RepeatsAfterTheWindow agree on
// every source type and category: a second notice with the same key a day later is refused exactly where the Go
// function says the source does not repeat, and stored exactly where it does.
func TestNotificationRepository_TheIndexPredicateAgreesWithRepeatsAfterTheWindow(t *testing.T) {
	t.Parallel()
	repo := newNotificationRepo(t)
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	ctx := tenantCtx(t, tid)
	categories := []notification.Category{
		notification.CategoryLeadAssigned, notification.CategoryLeadConverted, notification.CategoryOrderConfirmed,
		notification.CategoryOrderDelivered, notification.CategoryWorkItemAssigned, notification.CategoryWorkItemOverdue,
		notification.CategoryStockExpiring, notification.CategoryStockBelowReorder, notification.CategoryReminder,
		notification.CategoryMemberHandover, notification.CategoryTargetSet,
		notification.CategoryApprovalRequested, notification.CategoryApprovalDecided,
		notification.CategoryInvoiceDueSoon, notification.CategoryInvoiceOverdue, notification.CategoryChequeBounced,
		notification.CategoryPurchaseOrderOverdue, notification.CategoryPurchaseBillDue, notification.CategoryPurchaseJobWorkReturnDue,
		notification.CategoryEmailChange, notification.CategoryMembersAdded, notification.CategoryMemberSignedInElsewhere,
	}
	recipient := memberid.ID(uuid.NewString())
	mk := func(c notification.Category, typ, id string, at time.Time) *notification.Notification {
		n, err := notification.New(notification.NewInput{
			ID: notification.ID(uuid.NewString()), TenantID: tid, RecipientMembershipID: recipient, Category: c,
			Title: "t", SourceModule: "m", SourceEntityType: typ, SourceEntityID: id, Now: at,
		})
		require.NoError(t, err)
		return n
	}
	for _, typ := range subscribers.SourceTypes() {
		for _, c := range categories {
			id := typ + ":" + c.String()
			require.NoError(t, repo.Add(ctx, mk(c, typ, id, fixedNow)), "%s/%s first", typ, c)
			err := repo.Add(ctx, mk(c, typ, id, fixedNow.Add(24*time.Hour)))
			if notification.RepeatsAfterTheWindow(typ, c) {
				require.NoError(t, err, "%s/%s repeats: the index must not refuse it", typ, c)
			} else {
				require.ErrorIs(t, err, notification.ErrDuplicateInDedupWindow, "%s/%s is once-only: the index must hold it", typ, c)
			}
		}
	}
}

// Another company reads, counts, changes and marks nothing of this one's inbox, and a notice that
// is not there is ErrNotFound.
func TestNotificationRepository_AnotherCompanyAndAMissingRowFindNothing(t *testing.T) {
	t.Parallel()
	repo := newNotificationRepo(t)
	pool := repoFixture(t)
	tid, other := seedTenant(t, pool), seedTenant(t, pool)
	ctx, otherCtx := tenantCtx(t, tid), tenantCtx(t, other)
	recipient := memberid.ID(uuid.NewString())
	n := sourcedNotification(t, tid, recipient, memberid.ID(""), fixedNow)
	require.NoError(t, repo.Add(ctx, n))
	read := func(n *notification.Notification) (bool, error) { return true, n.MarkRead(fixedNow.Add(time.Minute)) }

	_, err := repo.GetByID(otherCtx, other, n.ID())
	require.ErrorIs(t, err, notification.ErrNotFound)
	require.ErrorIs(t, repo.UpdateByID(otherCtx, other, n.ID(), read), notification.ErrNotFound)
	page, err := repo.ListPageForRecipient(otherCtx, other, recipient, notification.ListFilter{}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, page.Items)
	count, err := repo.CountUnreadForRecipient(otherCtx, other, recipient)
	require.NoError(t, err)
	require.Zero(t, count)
	affected, err := repo.UpdateAllUnreadForRecipient(otherCtx, other, recipient, fixedNow.Add(time.Minute).UnixNano())
	require.NoError(t, err)
	require.Zero(t, affected)

	_, err = repo.GetByID(ctx, tid, notification.ID(uuid.NewString()))
	require.ErrorIs(t, err, notification.ErrNotFound)
	got, err := repo.GetByID(ctx, tid, n.ID())
	require.NoError(t, err)
	require.Equal(t, notification.StateUnread, got.State())
}
