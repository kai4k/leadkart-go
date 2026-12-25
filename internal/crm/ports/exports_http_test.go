package ports

import (
	"context"
	"log/slog"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
)

// What a member types into a lead filter can name a person, so the export audit keeps only that it was set.
func TestLeadsExport_AuditKeepsNoTypedText(t *testing.T) {
	t.Parallel()
	x := leadsExport(slog.New(slog.DiscardHandler), app.Application{}, nil)
	q := url.Values{}
	for _, key := range []string{"name", "phone", "gstin", "city", "district", "pincode", "product_range", "dosage_form"} {
		q.Set(key, "9876543210")
	}

	kept := tablehttp.AuditParams(q, x.Spec, x.TextParams)

	require.Len(t, kept, len(q))
	for key, value := range kept {
		require.Equal(t, "set", value, key)
	}
}

// A file built with the whole lead scope is refused at download once the requester loses that scope.
func TestLeadsExport_DownloadRechecksTheLeadScope(t *testing.T) {
	t.Parallel()
	perms := permission.IdentityPermissions.Crm.Leads
	x := leadsExport(slog.New(slog.DiscardHandler), app.Application{}, nil)

	require.ElementsMatch(t, []string{perms.ReadAll, perms.ReadTeam, perms.ReadUnassigned}, x.Builder(nil).IfHeld)
}

type fixedNames map[string]string

func (f fixedNames) MemberNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return f, nil
}

// The file names each lead's owner, drops the +91 a dealer never types, and leaves a pooled or phoneless lead blank.
func TestLeadsExport_OwnerNamesAndMobilesAsTheFileShowsThem(t *testing.T) {
	t.Parallel()
	rows, err := withOwnerNames(t.Context(), fixedNames{"m1": "Asha"}, query.ListLeadsQuery{}, []query.LeadView{
		{AssigneeMembershipID: "m1", PhoneE164: "+919800000001"},
		{},
	})
	require.NoError(t, err)

	got := map[string][]tablehttp.Cell{}
	for _, c := range leadExportColumns(330) {
		if c.Key == "owner" || c.Key == "mobile" {
			got[c.Key] = []tablehttp.Cell{c.Value(rows[0]), c.Value(rows[1])}
		}
	}

	require.Equal(t, []tablehttp.Cell{tablehttp.Text("Asha"), tablehttp.Text("")}, got["owner"])
	require.Equal(t, []tablehttp.Cell{tablehttp.Text("9800000001"), tablehttp.Text("")}, got["mobile"])
}

func TestRemindersExport_RechecksScopeAndKeepsNoTypedText(t *testing.T) {
	t.Parallel()
	perms := permission.IdentityPermissions.Crm.Leads
	x := remindersExport(slog.New(slog.DiscardHandler), app.Application{}, nil)
	q := url.Values{"name": {"Asha"}, "phone": {"9876543210"}}

	require.Equal(t, map[string]string{"name": "set", "phone": "set"}, tablehttp.AuditParams(q, x.Spec, x.TextParams))
	require.ElementsMatch(t, []string{perms.ReadAll, perms.ReadTeam, perms.ReadUnassigned}, x.Builder(nil).IfHeld)
}
