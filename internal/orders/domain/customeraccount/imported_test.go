package customeraccount_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
)

const (
	importTenant = "6a1f0c2e-1111-4c1d-9e0a-000000000001"
	importLead   = "6a1f0c2e-2222-4c1d-9e0a-000000000002"
	importMember = "6a1f0c2e-3333-4c1d-9e0a-000000000003"
)

func TestNewImported_IsVersionOneWithItsImportChange(t *testing.T) {
	t.Parallel()
	now := day("2026-12-10")
	a, err := customeraccount.NewImported(importTenant, importLead, ptr(30), ptr(int64(5000000)), importOrigin(t), importMember, uuid.Nil, now)
	require.NoError(t, err)
	require.Equal(t, 30, *a.TermsDays())
	require.Equal(t, int64(5000000), *a.LimitPaise())
	require.Equal(t, customeraccount.HoldAuto, a.Hold())
	require.EqualValues(t, 1, a.Version())
	require.EqualValues(t, importMember, a.UpdatedBy())
	require.Equal(t, now, a.UpdatedAt())
	require.Equal(t, []customeraccount.Change{{
		Version: 1, TermsDays: ptr(30), LimitPaise: ptr(int64(5000000)), Hold: customeraccount.HoldAuto,
		Reason: customeraccount.ImportedReason, By: importMember, At: now,
	}}, a.PullChanges())
}

func TestNewImported_ByAnOperatorRecordsThePerson(t *testing.T) {
	t.Parallel()
	op := uuid.New()
	a, err := customeraccount.NewImported(importTenant, importLead, ptr(0), nil, importOrigin(t), "", op, day("2026-12-10"))
	require.NoError(t, err)
	require.Empty(t, a.UpdatedBy())
	ch := a.PullChanges()
	require.Len(t, ch, 1)
	require.Equal(t, op, ch[0].Operator)
	require.Empty(t, ch[0].By)
}

func TestNewImported_Refusals(t *testing.T) {
	t.Parallel()
	now := day("2026-12-10")
	for name, tc := range map[string]struct {
		tenant, lead string
		terms        *int
		limit        *int64
		member       string
		op           uuid.UUID
		at           time.Time
		want         error
	}{
		"no tenant":          {"", importLead, ptr(30), nil, importMember, uuid.Nil, now, customeraccount.ErrInvalid},
		"no lead":            {importTenant, "", ptr(30), nil, importMember, uuid.Nil, now, customeraccount.ErrInvalid},
		"terms out of range": {importTenant, importLead, ptr(366), nil, importMember, uuid.Nil, now, customeraccount.ErrInvalid},
		"negative terms":     {importTenant, importLead, ptr(-1), nil, importMember, uuid.Nil, now, customeraccount.ErrInvalid},
		"negative limit":     {importTenant, importLead, nil, ptr(int64(-1)), importMember, uuid.Nil, now, customeraccount.ErrInvalid},
		"no author":          {importTenant, importLead, ptr(30), nil, "", uuid.Nil, now, completeness.ErrAuthor},
		"two authors":        {importTenant, importLead, ptr(30), nil, importMember, uuid.New(), now, completeness.ErrAuthor},
		"no clock":           {importTenant, importLead, ptr(30), nil, importMember, uuid.Nil, time.Time{}, customeraccount.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := customeraccount.NewImported(tenant.ID(tc.tenant), tc.lead, tc.terms, tc.limit, importOrigin(t), membership.ID(tc.member), tc.op, tc.at)
			require.ErrorIs(t, err, tc.want)
		})
	}
}

func importOrigin(t *testing.T) bulkimport.Origin {
	t.Helper()
	o, err := bulkimport.NewOrigin(uuid.MustParse("6a1f0c2e-4444-4c1d-9e0a-000000000004"), "CUST-1")
	require.NoError(t, err)
	return o
}

// An imported account is NewAccount plus one Change: the same account a person's first Change makes,
// plus its provenance, and the import's one history row.
func TestNewImported_IsNewAccountPlusChange(t *testing.T) {
	t.Parallel()
	now := day("2026-12-10")
	imported, err := customeraccount.NewImported(importTenant, importLead, ptr(30), ptr(int64(5000000)), importOrigin(t), importMember, uuid.Nil, now)
	require.NoError(t, err)

	byHand, err := customeraccount.NewAccount(importTenant, importLead)
	require.NoError(t, err)
	require.NoError(t, byHand.Change(customeraccount.ChangeInput{TermsDays: ptr(30), LimitPaise: ptr(int64(5000000)),
		Hold: customeraccount.HoldAuto, Reason: customeraccount.ImportedReason, By: importMember, Now: now}))

	require.Equal(t, byHand.Version(), imported.Version())
	require.Equal(t, byHand.TermsDays(), imported.TermsDays())
	require.Equal(t, byHand.LimitPaise(), imported.LimitPaise())
	require.Equal(t, byHand.PullChanges(), imported.PullChanges())
	require.Equal(t, importOrigin(t), imported.Origin())
}

// Both factories record Registered, with the source that tells the paths apart.
func TestFactories_RecordRegistered(t *testing.T) {
	t.Parallel()
	byHand, err := customeraccount.NewAccount(importTenant, importLead)
	require.NoError(t, err)
	require.Equal(t, []customeraccount.Registered{{TenantID: importTenant, LeadID: importLead, Source: customeraccount.SourceManual}}, byHand.PullEvents())
	require.Empty(t, byHand.PullEvents(), "pulled once")

	imported, err := customeraccount.NewImported(importTenant, importLead, ptr(30), nil, importOrigin(t), importMember, uuid.Nil, day("2026-12-10"))
	require.NoError(t, err)
	require.Equal(t, []customeraccount.Registered{{TenantID: importTenant, LeadID: importLead, Source: customeraccount.SourceImport, Origin: importOrigin(t)}}, imported.PullEvents())
}
