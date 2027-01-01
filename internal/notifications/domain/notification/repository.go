package notification

import (
	"context"
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ErrNotFound — no row for the (tenantID, id) pair. Map to HTTP 404.
var ErrNotFound = errors.New("notification: not found")

// ErrDuplicateInDedupWindow — partial unique index caught a fresh
// Add inside the 5-minute dedup window for the same
// (recipient, source_entity_type, source_entity_id, category). The
// subscriber treats this as success (the previous-emitted notification
// is the one the recipient already has).
var ErrDuplicateInDedupWindow = errors.New("notification: duplicate within dedup window")

// ListFilter narrows a [Repository.ListPage] query. Empty fields are
// no-filter; State filters on a single state when set.
type ListFilter struct {
	State    State
	Category Category
	// IncludeDismissed keeps the dismissed notifications in a list with no State (INB-C1: an inbox lists
	// the live ones by default). A State filter decides on its own: State dismissed lists only those.
	IncludeDismissed bool
}

// ShowsDismissed reports whether the filter's list holds dismissed notifications.
func (f ListFilter) ShowsDismissed() bool {
	if f.State != "" {
		return f.State == StateDismissed
	}
	return f.IncludeDismissed
}

// Repository persists [Notification] aggregates.
type Repository interface {
	// Add persists a brand-new Notification. Returns
	// [ErrDuplicateInDedupWindow] when the partial unique index
	// catches a duplicate from the producer-side replay.
	Add(ctx context.Context, n *Notification) error

	// GetByID returns the aggregate or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*Notification, error)

	// UpdateByID runs mutator inside a UoW tx; (true, nil) persists +
	// drains events; (false, nil) is a no-op; non-nil err rolls back.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID,
		mutator func(*Notification) (bool, error)) error

	// ListPageForRecipient returns the recipient's inbox, ordered
	// newest first via keyset pagination (per ADR 0038).
	ListPageForRecipient(
		ctx context.Context,
		tenantID tenancy.ID,
		recipient memberid.ID,
		filter ListFilter,
		cursor pagination.Cursor,
		pageSize int,
	) (pagination.Page[*Notification], error)

	// CountUnreadForRecipient returns the number of unread notifications
	// for the recipient — drives the badge in the UI. Persistence-verb
	// shape (Count) per TDL canon §3.
	CountUnreadForRecipient(ctx context.Context, tenantID tenancy.ID, recipient memberid.ID) (int64, error)

	// UpdateAllUnreadForRecipient bulk-flips every unread notification
	// for the recipient to read with the supplied timestamp. Returns
	// the number of rows affected. Persistence-verb shape (Update) per
	// TDL canon §3 — the business-verb "MarkRead" lives on the
	// aggregate; this is the SQL-side bulk equivalent used by the
	// inbox `read-all` HTTP handler.
	UpdateAllUnreadForRecipient(
		ctx context.Context, tenantID tenancy.ID, recipient memberid.ID, readAt int64,
	) (int64, error)

	// UpdateByKeys records whether the member wants no more notices of this category, adding the row on the
	// member's first choice.
	UpdateByKeys(ctx context.Context, tenantID tenancy.ID, member memberid.ID, c Category, muted bool, at time.Time) error

	// ListMuted returns the categories the member has switched off.
	ListMuted(ctx context.Context, tenantID tenancy.ID, member memberid.ID) ([]Category, error)
}

// RepeatsAfterTheWindow reports whether a notice of this source type and category may legitimately reach the same
// recipient with the same source id again later: a lead assigned to the same member a second time, a work item
// assigned or overdue again, a cheque that bounces again. Those keep the 5-minute window against a redelivery. Every
// other notice is one per recipient and source id, whatever is delivered twice and however late (a unique index holds
// it): a source that is new is once-only until it is listed here on purpose.
func RepeatsAfterTheWindow(sourceType string, c Category) bool {
	switch sourceType {
	case "work_item", "cheque_bounced":
		return true
	case "lead":
		return c == CategoryLeadAssigned
	}
	return false
}
