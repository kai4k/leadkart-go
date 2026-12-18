package remindertest

import (
	"context"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

var _ reminder.ClosedLister = (*FakeRepository)(nil)

// ListClosedByLead mirrors the adapter's keyset page of a lead's closed reminders: newest closed
// first on (closed instant, id).
func (r *FakeRepository) ListClosedByLead(_ context.Context, tenantID tenant.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*reminder.Reminder], error) {
	var rows []*reminder.Reminder
	for _, rem := range r.ByID {
		if rem.TenantID() == tenantID && rem.LeadID() == leadID && rem.State() != reminder.StatePending {
			rows = append(rows, rem)
		}
	}
	slices.SortFunc(rows, func(a, b *reminder.Reminder) int {
		if c := b.ClosedAt().Compare(a.ClosedAt()); c != 0 {
			return c
		}
		return strings.Compare(b.ID().String(), a.ID().String())
	})
	if cursor != (pagination.Cursor{}) {
		rows = slices.DeleteFunc(rows, func(rem *reminder.Reminder) bool {
			c := rem.ClosedAt().Compare(cursor.SortValue)
			return c > 0 || (c == 0 && rem.ID().String() >= cursor.ID)
		})
	}
	return pagination.BuildPage(rows, pagination.ClampPageSize(pageSize), pagination.BindTenant(pagination.ListCrmClosedReminders, tenantID), func(rem *reminder.Reminder) pagination.Cursor {
		return pagination.Cursor{SortValue: rem.ClosedAt(), ID: rem.ID().String()}
	})
}
