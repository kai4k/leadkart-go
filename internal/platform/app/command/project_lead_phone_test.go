package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// recordingProjection keeps the newest number per (company, lead) as the real projection does: an older call changes nothing.
type recordingProjection struct {
	rows  map[string]command.LeadPhone
	at    map[string]time.Time
	calls int
}

func newRecordingProjection() *recordingProjection {
	return &recordingProjection{rows: map[string]command.LeadPhone{}, at: map[string]time.Time{}}
}

func (p *recordingProjection) Upsert(_ context.Context, tenantID platformlead.TenantID, rows []command.LeadPhone, at time.Time) error {
	p.calls++
	for _, r := range rows {
		k := tenantID.String() + "/" + r.LeadID
		if prev, ok := p.at[k]; ok && prev.After(at) {
			continue
		}
		p.rows[k], p.at[k] = r, at
	}
	return nil
}

func projectionFixture() (command.ProjectLeadPhonesHandler, *recordingProjection) {
	p := newRecordingProjection()
	return command.NewProjectLeadPhonesHandler(p, nowFunc), p
}

func TestProjectLeadPhone_UpsertsPerLead(t *testing.T) {
	t.Parallel()
	h, p := projectionFixture()
	tenant, lead := platformlead.TenantID(ids.NewV7().String()), ids.NewV7().String()
	first := nowFunc()

	require.NoError(t, h.Handle(t.Context(), command.ProjectLeadPhonesCommand{TenantID: tenant, At: first, Leads: []command.LeadPhone{{LeadID: lead, PhoneE164: "+919811100001"}}}))
	require.NoError(t, h.Handle(t.Context(), command.ProjectLeadPhonesCommand{TenantID: tenant, At: first.Add(time.Minute), Leads: []command.LeadPhone{{LeadID: lead, PhoneE164: "+919811100002"}}}))
	require.Equal(t, "+919811100002", p.rows[tenant.String()+"/"+lead].PhoneE164, "a later event replaces the lead's number")
	require.Len(t, p.rows, 1, "one row per lead")
}

func TestProjectLeadPhone_AnOlderEventDoesNotReplaceANewerOne(t *testing.T) {
	t.Parallel()
	h, p := projectionFixture()
	tenant, lead := platformlead.TenantID(ids.NewV7().String()), ids.NewV7().String()
	at := nowFunc()

	require.NoError(t, h.Handle(t.Context(), command.ProjectLeadPhonesCommand{TenantID: tenant, At: at.Add(time.Minute), Leads: []command.LeadPhone{{LeadID: lead, PhoneE164: "+919811100002"}}}))
	require.NoError(t, h.Handle(t.Context(), command.ProjectLeadPhonesCommand{TenantID: tenant, At: at, Leads: []command.LeadPhone{{LeadID: lead, PhoneE164: "+919811100001"}}}))
	require.Equal(t, "+919811100002", p.rows[tenant.String()+"/"+lead].PhoneE164)
}

func TestProjectLeadPhone_NothingToRecordWritesNothing(t *testing.T) {
	t.Parallel()
	h, p := projectionFixture()
	require.NoError(t, h.Handle(t.Context(), command.ProjectLeadPhonesCommand{TenantID: platformlead.TenantID(ids.NewV7().String())}))
	require.Zero(t, p.calls)
}

func TestProjectLeadPhone_RefusesAnIdThatIsNotAUUID(t *testing.T) {
	t.Parallel()
	h, p := projectionFixture()
	require.Error(t, h.Handle(t.Context(), command.ProjectLeadPhonesCommand{TenantID: platformlead.TenantID("nope"), Leads: []command.LeadPhone{{LeadID: ids.NewV7().String(), PhoneE164: "+919811100001"}}}))
	require.Error(t, h.Handle(t.Context(), command.ProjectLeadPhonesCommand{TenantID: platformlead.TenantID(ids.NewV7().String()), Leads: []command.LeadPhone{{LeadID: "nope"}}}))
	require.Zero(t, p.calls)
}
