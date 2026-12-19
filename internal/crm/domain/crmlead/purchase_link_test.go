package crmlead_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// A bought number the company already holds is attached to the lead that holds it: the lead keeps
// its owner and profile, records the link and the fact.
func TestAttachPurchase_LinksAndRecords(t *testing.T) {
	t.Parallel()
	l, now := handLead(t)
	l.PullEvents()
	purchase, platformLead := ids.NewV7().String(), ids.NewV7().String()

	require.NoError(t, l.AttachPurchase(purchase, platformLead, now.Add(time.Hour)))

	require.Equal(t, []crmlead.PurchaseLink{{PurchaseID: purchase, PlatformLeadID: platformLead, At: now.Add(time.Hour)}}, l.PullPurchaseLinks())
	require.Empty(t, l.PullPurchaseLinks(), "drained once")
	require.Equal(t, []crmlead.Event{crmlead.PurchaseAttachedEvent{
		LeadID: l.ID(), TenantID: l.TenantID(), PurchaseID: purchase, PlatformLeadID: platformLead, At: now.Add(time.Hour)}}, l.PullEvents())
	require.Equal(t, "Mahesh Agarwal", l.Profile().ContactName, "the profile is left as it is")
}

func TestAttachPurchase_RefusesWhatIsNotAnID(t *testing.T) {
	t.Parallel()
	l, now := handLead(t)
	require.ErrorIs(t, l.AttachPurchase("nope", ids.NewV7().String(), now), crmlead.ErrInvalid)
	require.ErrorIs(t, l.AttachPurchase(ids.NewV7().String(), "", now), crmlead.ErrInvalid)
	require.ErrorIs(t, l.AttachPurchase(ids.NewV7().String(), ids.NewV7().String(), time.Time{}), crmlead.ErrInvalid)
}
