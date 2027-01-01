package contactupload_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

var at = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

func newUpload(t *testing.T) *contactupload.Upload {
	t.Helper()
	u, err := contactupload.New(contactupload.ID(ids.NewV7().String()), "  april.xlsx ", unverifiedcontact.MembershipID(ids.NewV7().String()), at)
	require.NoError(t, err)
	return u
}

var standard = platformlead.TierConfig{Code: platformlead.TierStandard, DefaultSaleLimit: 6, BasePricePaisa: 50000}

func TestNew_TrimsTheNameAndStartsOpenAndEmpty(t *testing.T) {
	t.Parallel()
	u := newUpload(t)
	require.Equal(t, "april.xlsx", u.FileName())
	require.Zero(t, u.Rows())
	require.Zero(t, u.Created())
	require.Nil(t, u.Approval())
}

func TestNew_RefusesWhatIsMissing(t *testing.T) {
	t.Parallel()
	by := unverifiedcontact.MembershipID(ids.NewV7().String())
	for name, c := range map[string]struct {
		id   string
		file string
		by   unverifiedcontact.MembershipID
		now  time.Time
	}{
		"id":   {"x", "f.xlsx", by, at},
		"file": {ids.NewV7().String(), "  ", by, at},
		"by":   {ids.NewV7().String(), "f.xlsx", "", at},
		"now":  {ids.NewV7().String(), "f.xlsx", by, time.Time{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := contactupload.New(contactupload.ID(c.id), c.file, c.by, c.now)
			require.ErrorIs(t, err, contactupload.ErrInvalid)
		})
	}
}

func TestAddChunk_ExtendsTheCounts(t *testing.T) {
	t.Parallel()
	u := newUpload(t)
	require.NoError(t, u.AddChunk(500, 500))
	require.NoError(t, u.AddChunk(120, 120))
	require.Equal(t, 620, u.Rows())
	require.Equal(t, 620, u.Created())
	require.ErrorIs(t, u.AddChunk(0, 0), contactupload.ErrInvalid)
	require.ErrorIs(t, u.AddChunk(3, 4), contactupload.ErrInvalid)
}

func TestApprove_OnceAndNeedsAReason(t *testing.T) {
	t.Parallel()
	u := newUpload(t)
	by := unverifiedcontact.MembershipID(ids.NewV7().String())
	limit := 5
	err := u.Approve(contactupload.Approval{Tier: platformlead.TierStandard, SaleLimit: &limit, Reason: "  "}, standard, by, at)
	fe, ok := fieldcheck.Of(err)
	require.True(t, ok, "a blank reason is a field refusal: %v", err)
	require.Equal(t, "reason", fe.Field)
	require.Equal(t, "reason_required", fe.Code)

	require.NoError(t, u.Approve(contactupload.Approval{Tier: platformlead.TierStandard, SaleLimit: &limit, Reason: " the list was called "}, standard, by, at))
	got := u.Approval()
	require.NotNil(t, got)
	require.Equal(t, "the list was called", got.Reason)
	require.Equal(t, by, got.By)
	require.Equal(t, at, got.At)

	err = u.Approve(contactupload.Approval{Tier: platformlead.TierStandard, Reason: "again"}, standard, by, at)
	require.ErrorIs(t, err, contactupload.ErrAlreadyApproved)
}

func TestApprove_RefusesWhatTheTierAndBoundsRefuse(t *testing.T) {
	t.Parallel()
	by := unverifiedcontact.MembershipID(ids.NewV7().String())
	zero, big := 0, int64(10_000_001)
	for name, a := range map[string]contactupload.Approval{
		"tier":  {Tier: "gold", Reason: "r"},
		"limit": {Tier: platformlead.TierStandard, SaleLimit: &zero, Reason: "r"},
		"price": {Tier: platformlead.TierStandard, PriceOverridePaisa: &big, Reason: "r"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u := newUpload(t)
			err := u.Approve(a, standard, by, at)
			require.ErrorIs(t, err, platformlead.ErrInvalid)
			require.Nil(t, u.Approval())
		})
	}
}

// An approval covers the contacts that exist when it is given: once approved the upload takes no more chunks.
func TestAddChunk_RefusedAfterApproval(t *testing.T) {
	t.Parallel()
	u := newUpload(t)
	require.NoError(t, u.AddChunk(10, 10))
	require.NoError(t, u.Approve(contactupload.Approval{Tier: platformlead.TierStandard, Reason: "called them"}, standard, unverifiedcontact.MembershipID(ids.NewV7().String()), at))
	require.ErrorIs(t, u.AddChunk(5, 5), contactupload.ErrAlreadyApproved)
	require.Equal(t, 10, u.Created())
}
