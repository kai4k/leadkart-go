package subscribers_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
)

type fakeOwnerProjection struct {
	leads []crmlead.ID
	err   error
}

func (f *fakeOwnerProjection) ProjectLeadOwner(_ context.Context, _ tenancy.ID, l crmlead.ID) error {
	f.leads = append(f.leads, l)
	return f.err
}

func TestReminderLeadOwner_IsRegisteredReplaySafe(t *testing.T) {
	t.Parallel()
	hs := subscribers.ReminderLeadOwnerHandlers(subscribers.NewReminderLeadOwnerSubscriber(&fakeOwnerProjection{}))
	require.Len(t, hs, 1)
	require.Equal(t, subscribers.HandlerReminderLeadOwner, hs[0].HandlerName())
	require.Equal(t, []string{subscribers.HandlerReminderLeadOwner}, messaging.ReplaySafeHandlerNames(hs))
}
