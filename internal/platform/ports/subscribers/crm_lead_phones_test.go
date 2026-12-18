package subscribers_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/ports/subscribers"
)

type phoneRows map[string]string

func (p phoneRows) Upsert(_ context.Context, tenantID platformlead.TenantID, rows []command.LeadPhone, _ time.Time) error {
	for _, r := range rows {
		p[tenantID.String()+"/"+r.LeadID] = r.PhoneE164
	}
	return nil
}

func TestProjectCrmLeadPhones_RecordsTheLeadsThatHoldANumber(t *testing.T) {
	t.Parallel()
	rows := phoneRows{}
	h := subscribers.NewProjectCrmLeadPhones(command.NewProjectLeadPhonesHandler(rows, func() time.Time { return testNow }))
	tenant, withPhone, without := uuid.New(), uuid.New(), uuid.New()

	ev := &crmevents.LeadsRegisteredV1{TenantIDClaim: tenant, Source: "manual", OccurredAtUTC: testNow, Items: []crmevents.RegisteredLead{
		{LeadID: withPhone, PhoneE164: "+919811100001"}, {LeadID: without},
	}}
	require.NoError(t, h.Handle(t.Context(), ev))
	require.NoError(t, h.Handle(t.Context(), ev), "a redelivered event writes the same rows")
	require.Equal(t, phoneRows{tenant.String() + "/" + withPhone.String(): "+919811100001"}, rows, "a lead with no number has no row")
}

func TestProjectCrmLeadPhoneChange_ReplacesTheNumber(t *testing.T) {
	t.Parallel()
	rows := phoneRows{}
	h := subscribers.NewProjectCrmLeadPhoneChange(command.NewProjectLeadPhonesHandler(rows, func() time.Time { return testNow }))
	tenant, lead := uuid.New(), uuid.New()

	require.NoError(t, h.Handle(t.Context(), &crmevents.CrmLeadPhoneChangedV1{TenantIDClaim: tenant, LeadID: lead, PhoneE164: "+919811100002", OccurredAtUTC: testNow}))
	require.Equal(t, "+919811100002", rows[tenant.String()+"/"+lead.String()])
	require.NoError(t, h.Handle(t.Context(), &crmevents.CrmLeadPhoneChangedV1{TenantIDClaim: tenant, LeadID: lead, OccurredAtUTC: testNow}))
	require.Empty(t, rows[tenant.String()+"/"+lead.String()], "a lead whose number is cleared holds none")
}
