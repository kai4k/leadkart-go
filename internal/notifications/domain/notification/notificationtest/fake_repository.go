// Package notificationtest provides the in-memory FakeRepository
// implementing [notification.Repository]. TDL canon.
package notificationtest

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// FakeRepository is an in-memory [notification.Repository].
type FakeRepository struct {
	Store         map[notification.ID]*notification.Notification
	DrainedEvents []notification.Event
	muted         map[mute]bool
}

type mute struct {
	tenant   tenancy.ID
	member   memberid.ID
	category notification.Category
}

// NewFakeRepository constructs an empty fake.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Store: make(map[notification.ID]*notification.Notification), muted: map[mute]bool{}}
}

// Compile-time interface conformance.
var _ notification.Repository = (*FakeRepository)(nil)

// Add satisfies [notification.Repository]. One sourced notice per recipient, source, category and source event.
func (r *FakeRepository) Add(_ context.Context, n *notification.Notification) error {
	if n.SourceEntityID() != "" {
		for _, existing := range r.Store {
			if existing.TenantID() == n.TenantID() &&
				existing.RecipientMembershipID() == n.RecipientMembershipID() &&
				existing.Category() == n.Category() &&
				existing.SourceModule() == n.SourceModule() &&
				existing.SourceEntityType() == n.SourceEntityType() &&
				existing.SourceEntityID() == n.SourceEntityID() &&
				existing.SourceEventID() == n.SourceEventID() {
				return notification.ErrDuplicateNotice
			}
		}
	}
	r.Store[n.ID()] = n
	r.DrainedEvents = append(r.DrainedEvents, n.PullEvents()...)
	return nil
}

// GetByID satisfies [notification.Repository].
func (r *FakeRepository) GetByID(
	_ context.Context, tenantID tenancy.ID, id notification.ID,
) (*notification.Notification, error) {
	n, ok := r.Store[id]
	if !ok || n.TenantID() != tenantID {
		return nil, notification.ErrNotFound
	}
	return n, nil
}

// UpdateByID satisfies [notification.Repository].
func (r *FakeRepository) UpdateByID(
	ctx context.Context, tenantID tenancy.ID, id notification.ID,
	mutator func(*notification.Notification) (bool, error),
) error {
	n, err := r.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	changed, mErr := mutator(n)
	if mErr != nil {
		return mErr
	}
	if !changed {
		return nil
	}
	r.DrainedEvents = append(r.DrainedEvents, n.PullEvents()...)
	return nil
}

// ListPageForRecipient satisfies [notification.Repository]. Returns
// recipient inbox ordered newest first.
func (r *FakeRepository) ListPageForRecipient(
	_ context.Context, tenantID tenancy.ID, recipient memberid.ID,
	filter notification.ListFilter, _ pagination.Cursor, pageSize int,
) (pagination.Page[*notification.Notification], error) {
	if pageSize <= 0 {
		pageSize = 50
	}
	matched := make([]*notification.Notification, 0)
	for _, n := range r.Store {
		if n.TenantID() != tenantID || n.RecipientMembershipID() != recipient {
			continue
		}
		if filter.State != "" && n.State() != filter.State {
			continue
		}
		if len(filter.Categories) > 0 && !slices.Contains(filter.Categories, n.Category()) {
			continue
		}
		if n.State() == notification.StateDismissed && !filter.ShowsDismissed() {
			continue
		}
		matched = append(matched, n)
	}
	slices.SortFunc(matched, func(a, b *notification.Notification) int {
		return cmp.Or(
			b.CreatedAt().Compare(a.CreatedAt()), // created_at DESC
			cmp.Compare(b.ID(), a.ID()),          // id DESC tiebreaker
		)
	})
	hasMore := false
	if len(matched) > pageSize {
		matched = matched[:pageSize]
		hasMore = true
	}
	return pagination.Page[*notification.Notification]{
		Items:   matched,
		HasMore: hasMore,
	}, nil
}

// LatestIDForRecipient satisfies [notification.Repository].
func (r *FakeRepository) LatestIDForRecipient(
	_ context.Context, tenantID tenancy.ID, recipient memberid.ID,
) (string, error) {
	var latest *notification.Notification
	for _, n := range r.Store {
		if n.TenantID() == tenantID && n.RecipientMembershipID() == recipient &&
			(latest == nil || n.CreatedAt().After(latest.CreatedAt())) {
			latest = n
		}
	}
	if latest == nil {
		return "", nil
	}
	return latest.ID().String(), nil
}

// CountUnreadForRecipient satisfies [notification.Repository].
func (r *FakeRepository) CountUnreadForRecipient(
	_ context.Context, tenantID tenancy.ID, recipient memberid.ID,
) (int64, error) {
	var count int64
	for _, n := range r.Store {
		if n.TenantID() == tenantID &&
			n.RecipientMembershipID() == recipient &&
			n.State() == notification.StateUnread {
			count++
		}
	}
	return count, nil
}

// UpdateAllUnreadForRecipient satisfies [notification.Repository].
// Flips every unread row to read with the supplied timestamp. The
// signature takes int64 unix-nano per the canonical Postgres
// timestamptz translation; tests pass time.Now().UnixNano().
func (r *FakeRepository) UpdateAllUnreadForRecipient(
	_ context.Context, tenantID tenancy.ID, recipient memberid.ID, readAt int64,
) (int64, error) {
	var affected int64
	at := time.Unix(0, readAt).UTC()
	for _, n := range r.Store {
		if n.TenantID() == tenantID &&
			n.RecipientMembershipID() == recipient &&
			n.State() == notification.StateUnread {
			if err := n.MarkRead(at); err == nil {
				affected++
				r.DrainedEvents = append(r.DrainedEvents, n.PullEvents()...)
			}
		}
	}
	return affected, nil
}

// UpdateByKeys satisfies [notification.Repository].
func (r *FakeRepository) UpdateByKeys(_ context.Context, tid tenancy.ID, member memberid.ID, c notification.Category, muted bool, _ time.Time) error {
	r.muted[mute{tid, member, c}] = muted
	return nil
}

// ListMuted satisfies [notification.Repository].
func (r *FakeRepository) ListMuted(_ context.Context, tid tenancy.ID, member memberid.ID) ([]notification.Category, error) {
	var out []notification.Category
	for k, muted := range r.muted {
		if muted && k.tenant == tid && k.member == member {
			out = append(out, k.category)
		}
	}
	return out, nil
}
