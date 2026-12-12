package subscribers_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
)

// The members-imported subscriber is gone (identity.members_registered.v1 replaces its input, design
// 4.8); Lane N's MembersRegisteredSubscriber tells the managers. The helper stays for the other
// notice tests.

func noticesFor(t *testing.T, repo *notificationtest.FakeRepository, tid, who uuid.UUID) []*notification.Notification {
	t.Helper()
	page, err := repo.ListPageForRecipient(t.Context(), tenant.ID(tid.String()), membership.ID(who.String()), notification.ListFilter{}, pagination.Cursor{}, 50)
	require.NoError(t, err)
	return page.Items
}
