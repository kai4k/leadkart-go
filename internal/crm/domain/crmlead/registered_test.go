package crmlead_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Every way a lead comes to be records Registered, once, with how it came to be: the manual factories as
// manual, a purchase as purchased, an import as import under its origin.
func TestCrmLead_EveryFactoryRecordsRegistered(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(ids.NewV7().String())
	origin := anOrigin()
	p := validProfile()
	p.Pincode = "560001"
	snap := crmlead.PurchaseSnapshot{PurchaseID: ids.NewV7().String(), PlatformLeadID: ids.NewV7().String(),
		ContactName: "Naresh Pharma", MobileE164: "+919812345678", PinCode: "560001", State: "Karnataka"}
	for _, tc := range []struct {
		name              string
		make              func(id crmlead.ID) (*crmlead.CrmLead, error)
		source            crmlead.RegisteredSource
		origin            *bulkimport.Origin
		stage             crmlead.Stage
		phone, purchaseID string
	}{
		{"New", func(id crmlead.ID) (*crmlead.CrmLead, error) { return crmlead.New(id, tid, p, "", fixedNow) }, crmlead.RegisteredManual, nil, crmlead.StageNew, p.PhoneE164, ""},
		{"NewManual", func(id crmlead.ID) (*crmlead.CrmLead, error) { return crmlead.NewManual(id, tid, p, "", fixedNow) }, crmlead.RegisteredManual, nil, crmlead.StageNew, p.PhoneE164, ""},
		{"NewFromPurchaseSnapshot", func(id crmlead.ID) (*crmlead.CrmLead, error) {
			return crmlead.NewFromPurchaseSnapshot(id, tid, snap, fixedNow)
		}, crmlead.RegisteredPurchased, nil, crmlead.StageNew, "+919812345678", snap.PurchaseID},
		{"NewImported", func(id crmlead.ID) (*crmlead.CrmLead, error) {
			return crmlead.NewImported(id, tid, crmlead.Profile{ContactName: "Sharma Medicals"}, origin, ids.NewV7().String(), uuid.Nil, fixedNow)
		}, crmlead.RegisteredImport, &origin, crmlead.StageConverted, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			id := crmlead.ID(ids.NewV7().String())
			l, err := tc.make(id)
			require.NoError(t, err)
			require.Equal(t, []crmlead.Event{crmlead.Registered{LeadID: id, TenantID: tid, Source: tc.source, Origin: tc.origin, Stage: tc.stage, Phone: l.Profile().PhoneE164, PurchaseID: tc.purchaseID, At: fixedNow}}, l.PullEvents())
			require.Equal(t, tc.phone, l.Profile().PhoneE164)
		})
	}
}
