//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the shared test Postgres.
// arch-test:no-synctest — a real Postgres can't be virtualised by synctest.
package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
)

// SQL-contract: crm.leads tags text[] and custom_fields jsonb round trip and the tag overlap filter.
// A lead's tags and custom fields are stored on create and on edit, and the list filters by tag (any of).
func TestLeadTagsAndCustomFields_PersistAndFilter(t *testing.T) {
	t.Parallel()
	w := newManualLeadWorld(t)
	ctx := withTenantCtxFromString(t.Context(), w.tid.String())
	by, field := uuid.NewString(), uuid.NewString()
	pool := crmRepoFixture(t)
	save := command.NewSaveLeadSettingsHandler(adapters.NewLeadSettingsRepository(pool, pg.NewTransactor(pool)),
		func() string { return field }, func() time.Time { return w.now })
	require.NoError(t, save.Handle(ctx, command.SaveLeadSettingsCommand{TenantID: w.tid, By: by, Input: leadsettings.Input{
		MatureAfterDays: 90, CustomFields: []leadsettings.CustomField{{Label: "Doctor", Active: true}},
	}}))

	p := handProfile("+919876500001")
	p.Tags = []string{"VIP", " expo "}
	p.CustomFields = map[string]string{field: "Dr. Rao"}
	tagged, err := w.create.Handle(ctx, command.CreateLeadCommand{TenantID: w.tid, Profile: p, CreatedByMembershipID: by})
	require.NoError(t, err)
	_, err = w.create.Handle(ctx, command.CreateLeadCommand{TenantID: w.tid, Profile: handProfile("+919876500002"), CreatedByMembershipID: by})
	require.NoError(t, err)

	l, err := w.leads.GetByID(ctx, w.tid, tagged)
	require.NoError(t, err)
	require.Equal(t, []string{"vip", "expo"}, l.Profile().Tags)
	require.Equal(t, map[string]string{field: "Dr. Rao"}, l.Profile().CustomFields)

	list := func(tags ...string) []crmlead.ID {
		page, err := w.leads.ListSorted(ctx, w.tid, crmlead.ListFilter{Tags: tags}, listquery.Sort{Key: "created", Dir: listquery.Desc}, pagination.Cursor{}, 50)
		require.NoError(t, err)
		var out []crmlead.ID
		for _, item := range page.Items {
			out = append(out, item.Lead.ID())
		}
		return out
	}
	require.Equal(t, []crmlead.ID{tagged}, list("expo", "absent"))
	require.Empty(t, list("absent"))

	tags := []string{"dormant"}
	require.NoError(t, w.update.Handle(ctx, command.UpdateLeadProfileCommand{
		TenantID: w.tid, LeadID: tagged, Patch: crmlead.ProfilePatch{Tags: &tags, CustomFields: &map[string]string{field: ""}}, ChangedByMembershipID: by,
	}))
	l, err = w.leads.GetByID(ctx, w.tid, tagged)
	require.NoError(t, err)
	require.Equal(t, []string{"dormant"}, l.Profile().Tags)
	require.Empty(t, l.Profile().CustomFields)
	require.Equal(t, []crmlead.ID{tagged}, list("dormant"))
}
