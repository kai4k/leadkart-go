package bridges_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence/companylicencetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
)

func newTenant(t *testing.T) *tenant.Tenant {
	t.Helper()
	s, err := slug.New("acme-pharma")
	require.NoError(t, err)
	admin, err := email.New("admin@acme.test")
	require.NoError(t, err)
	tn, err := tenant.New(tenant.ID("0190a000-0000-7000-8000-00000000c0de"), s, "Acme Pharma Pvt Ltd", "Acme", admin,
		time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	return tn
}

// The Home reads the company profile's gaps from Identity's query, never a copy of the rule: a company
// created with only its name misses every statutory and contact field.
func TestCompanyGaps_AreTheTenantsMissingFields(t *testing.T) {
	t.Parallel()
	repo := tenanttest.NewFakeRepository()
	tn := newTenant(t)
	require.NoError(t, repo.Add(t.Context(), tn))
	b := bridges.CompanyGaps{Query: identityquery.NewCompanyGapsHandler(repo, companylicencetest.NewFakeRepository(), time.Now)}

	got, err := b.CompanyGaps(t.Context(), tenancy.ID(tn.ID().String()))
	require.NoError(t, err)
	require.Equal(t, tn.MissingFields(false), got)
	require.Equal(t, completeness.GapOf(completeness.KindCompany, tenant.FieldGSTIN), got[0])

	_, err = b.CompanyGaps(t.Context(), tenancy.ID("0190a000-0000-7000-8000-00000000dead"))
	require.ErrorIs(t, err, tenant.ErrNotFound)

	name, err := bridges.CompanyName{Query: identityquery.NewCompanyNameHandler(repo)}.Name(t.Context(), tenancy.ID(tn.ID().String()))
	require.NoError(t, err)
	require.Equal(t, tn.DisplayName(), name)
}

type fakeApproverFacts struct {
	platform tenant.ID
	holders  map[tenant.ID][]identityquery.RankedHolder
	supers   map[tenant.ID][]membership.ID
}

func (f fakeApproverFacts) PlatformTenantID(context.Context) (tenant.ID, error) {
	return f.platform, nil
}
func (f fakeApproverFacts) ActiveHoldersWithRank(_ context.Context, t tenant.ID, _ []string) ([]identityquery.RankedHolder, error) {
	return f.holders[t], nil
}
func (f fakeApproverFacts) ActiveSuperUsers(_ context.Context, t tenant.ID) ([]membership.ID, error) {
	return f.supers[t], nil
}

// The bridge carries the request to Identity's rule and its answer back: a company request is told to
// the Administrator tier above the requester, a staff request to the platform tenant's holders (the rule
// itself is tested with the handler).
func TestEmailChangeApprovers_ConvertToIdentitysRule(t *testing.T) {
	t.Parallel()
	const company, platform = tenant.ID("t-company"), tenant.ID("t-platform")
	facts := fakeApproverFacts{platform: platform, holders: map[tenant.ID][]identityquery.RankedHolder{
		company:  {{ID: "owner", Rank: 0}, {ID: "peer", Rank: 50}},
		platform: {{ID: "staff", Rank: 50}},
	}}
	b := bridges.EmailChangeApprovers{Query: identityquery.NewEmailChangeApproversHandler(facts)}

	got, err := b.CompanyEmailChangeApprovers(t.Context(), company, "requester", 50)
	require.NoError(t, err)
	require.Equal(t, []membership.ID{"owner"}, got)

	in, got, err := b.StaffEmailChangeApprovers(t.Context(), company, "owner")
	require.NoError(t, err)
	require.Equal(t, platform, in)
	require.Equal(t, []membership.ID{"staff"}, got)
}

type fakeSignedIn struct {
	members map[membership.ID]identityquery.SignedInElsewhereMember
	holders []membership.ID
}

func (f fakeSignedIn) GetMember(_ context.Context, _ tenant.ID, id membership.ID) (identityquery.SignedInElsewhereMember, error) {
	if m, ok := f.members[id]; ok {
		return m, nil
	}
	return identityquery.SignedInElsewhereMember{}, membership.ErrNotFound
}
func (f fakeSignedIn) PersonName(context.Context, person.ID) (string, error) { return "Asha Rao", nil }
func (f fakeSignedIn) ActiveMembershipsHoldingAny(context.Context, tenant.ID, []string) ([]membership.ID, error) {
	return f.holders, nil
}

// One device per login: the notice names the person and tells the company's deactivators and the
// member's Active manager, never the member (Identity's rule; the bridge converts).
func TestSignedInElsewhere_ConvertsIdentitysRecipients(t *testing.T) {
	t.Parallel()
	pid := uuid.New()
	facts := fakeSignedIn{
		members: map[membership.ID]identityquery.SignedInElsewhereMember{
			"m":    {ID: "m", PersonID: person.ID(pid.String()), Status: membership.StatusActive, ReportsTo: "boss"},
			"boss": {ID: "boss", PersonID: "other", Status: membership.StatusActive},
		},
		holders: []membership.ID{"admin", "m"},
	}
	b := bridges.SignedInElsewhere{Query: identityquery.NewSignedInElsewhereRecipientsHandler(facts)}

	got, err := b.SignedInElsewhere(t.Context(), pid, "t", "m")
	require.NoError(t, err)
	require.Equal(t, notificationscommand.SignedInElsewhere{Name: "Asha Rao", Tell: []membership.ID{"admin", "boss"}}, got)

	got, err = b.SignedInElsewhere(t.Context(), uuid.New(), "t", "m") // not this person's membership
	require.NoError(t, err)
	require.Empty(t, got.Tell)
}
