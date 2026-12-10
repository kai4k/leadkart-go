package customeraccount_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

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
	a, err := customeraccount.NewImported(importTenant, importLead, ptr(30), ptr(int64(5000000)), importMember, uuid.Nil, now)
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
	a, err := customeraccount.NewImported(importTenant, importLead, ptr(0), nil, "", op, day("2026-12-10"))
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
		"nothing to import":  {importTenant, importLead, nil, nil, importMember, uuid.Nil, now, customeraccount.ErrInvalid},
		"terms out of range": {importTenant, importLead, ptr(366), nil, importMember, uuid.Nil, now, customeraccount.ErrInvalid},
		"negative terms":     {importTenant, importLead, ptr(-1), nil, importMember, uuid.Nil, now, customeraccount.ErrInvalid},
		"negative limit":     {importTenant, importLead, nil, ptr(int64(-1)), importMember, uuid.Nil, now, customeraccount.ErrInvalid},
		"no author":          {importTenant, importLead, ptr(30), nil, "", uuid.Nil, now, completeness.ErrAuthor},
		"two authors":        {importTenant, importLead, ptr(30), nil, importMember, uuid.New(), now, completeness.ErrAuthor},
		"no clock":           {importTenant, importLead, ptr(30), nil, importMember, uuid.Nil, time.Time{}, customeraccount.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := customeraccount.NewImported(tenant.ID(tc.tenant), tc.lead, tc.terms, tc.limit, membership.ID(tc.member), tc.op, tc.at)
			require.ErrorIs(t, err, tc.want)
		})
	}
}
