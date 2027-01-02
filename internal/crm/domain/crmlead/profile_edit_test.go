package crmlead_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

func ptr[T any](v T) *T { return &v }

func handLead(t *testing.T) (*crmlead.CrmLead, time.Time) {
	t.Helper()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	l, err := crmlead.NewManual(crmlead.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()), crmlead.Profile{
		ContactName: "Mahesh Agarwal", PhoneE164: "+919876543210", City: "Indore", Pincode: "452001",
	}, ids.NewV7().String(), now)
	require.NoError(t, err)
	return l, now
}

func TestNewManual_NeedsAValidPincode(t *testing.T) {
	t.Parallel()
	for _, pin := range []string{"", "000000", "4520"} {
		_, err := crmlead.NewManual(crmlead.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()),
			crmlead.Profile{ContactName: "X", PhoneE164: "+919876543210", Pincode: pin}, ids.NewV7().String(), time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC))
		require.ErrorIs(t, err, crmlead.ErrPincodeInvalid, "pincode %q", pin)
		require.ErrorIs(t, err, crmlead.ErrInvalid)
	}
}

// RG2-M3: a lead stores its name and place trimmed, so " Mahesh Agarwal" is found by "mah" (the
// name key is the stored name) and shows without a stray space.
func TestNewManual_StoresTheNameAndPlaceTrimmed(t *testing.T) {
	t.Parallel()
	l, err := crmlead.NewManual(crmlead.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()), crmlead.Profile{
		ContactName: "  Mahesh Agarwal ", PhoneE164: "+919876543210", City: " Indore ", District: "Indore\t", StateCode: " 23", Pincode: "452001",
	}, ids.NewV7().String(), time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	p := l.Profile()
	require.Equal(t, "Mahesh Agarwal", p.ContactName)
	require.Equal(t, "Indore", p.City)
	require.Equal(t, "Indore", p.District)
	require.Equal(t, "23", p.StateCode)
}

// GOR-I1: a lead's state is a code from the one list; a name, a misspelling or a retired code is
// refused on its field, and an edit can clear it.
func TestProfile_StateIsACurrentGSTStateCode(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"Maharashtra", "Maharastra", "MH", "7", "28", "25", "99"} {
		_, err := crmlead.NewManual(crmlead.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()), crmlead.Profile{
			ContactName: "Pune Medicos", PhoneE164: "+919876543210", StateCode: bad, Pincode: "411001",
		}, ids.NewV7().String(), time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC))
		require.ErrorIs(t, err, crmlead.ErrStateCodeInvalid, "state %q", bad)
		require.ErrorIs(t, err, crmlead.ErrInvalid)
	}
	l, now := handLead(t)
	editor := ids.NewV7().String()
	changed, err := l.UpdateProfile(crmlead.ProfilePatch{StateCode: ptr("27")}, editor, now.Add(time.Hour))
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "27", l.Profile().StateCode)
	_, err = l.UpdateProfile(crmlead.ProfilePatch{StateCode: ptr("Maharashtra")}, editor, now.Add(2*time.Hour))
	require.ErrorIs(t, err, crmlead.ErrStateCodeInvalid)
	changed, err = l.UpdateProfile(crmlead.ProfilePatch{StateCode: ptr("")}, editor, now.Add(3*time.Hour))
	require.NoError(t, err)
	require.True(t, changed)
	require.Empty(t, l.Profile().StateCode)
}

func TestUpdateProfile_ChangesOnlyWhatIsSentAndStampsWho(t *testing.T) {
	t.Parallel()
	l, now := handLead(t)
	editor := ids.NewV7().String()
	later := now.Add(time.Hour)

	changed, err := l.UpdateProfile(crmlead.ProfilePatch{City: ptr("Ujjain"), BusinessType: ptr(crmlead.BusinessTypePCD)}, editor, later)
	require.NoError(t, err)
	require.True(t, changed)
	p := l.Profile()
	require.Equal(t, "Ujjain", p.City)
	require.Equal(t, crmlead.BusinessTypePCD, p.BusinessType)
	require.Equal(t, "Mahesh Agarwal", p.ContactName, "a field not sent stays")
	require.Equal(t, "+919876543210", p.PhoneE164)
	require.Equal(t, editor, l.ProfileUpdatedByMembershipID())
	require.Equal(t, later, l.ProfileUpdatedAt())
}

func TestUpdateProfile_SameValuesIsNoChange(t *testing.T) {
	t.Parallel()
	l, now := handLead(t)
	changed, err := l.UpdateProfile(crmlead.ProfilePatch{City: ptr("Indore"), ContactName: ptr("  Mahesh Agarwal ")}, ids.NewV7().String(), now.Add(time.Hour))
	require.NoError(t, err)
	require.False(t, changed)
	require.True(t, l.ProfileUpdatedAt().IsZero(), "nothing changed, nothing stamped")
}

func TestUpdateProfile_RefusesWhatTheWebWouldShowAsAFieldError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		patch crmlead.ProfilePatch
		want  error
	}{
		{"phone", crmlead.ProfilePatch{PhoneE164: ptr("12345")}, crmlead.ErrPhoneInvalid},
		{"pincode", crmlead.ProfilePatch{Pincode: ptr("000000")}, crmlead.ErrPincodeInvalid},
		{"a lead cannot lose its pincode", crmlead.ProfilePatch{Pincode: ptr("")}, crmlead.ErrPincodeInvalid},
		{"name", crmlead.ProfilePatch{ContactName: ptr("   ")}, crmlead.ErrContactNameRequired},
		{"business type", crmlead.ProfilePatch{BusinessType: ptr(crmlead.BusinessType("Retail"))}, crmlead.ErrBusinessTypeInvalid},
		{"medicine system", crmlead.ProfilePatch{MedicineSystem: ptr(crmlead.MedicineSystem("Unani"))}, crmlead.ErrMedicineSystemInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l, now := handLead(t)
			before := l.Profile()
			_, err := l.UpdateProfile(tc.patch, ids.NewV7().String(), now)
			require.ErrorIs(t, err, tc.want)
			require.ErrorIs(t, err, crmlead.ErrInvalid)
			require.Equal(t, before, l.Profile(), "a refused edit changes nothing")
		})
	}
}

func TestUpdateProfile_AConvertedLeadStillHasAContactToCorrect(t *testing.T) {
	t.Parallel()
	l, now := handLead(t)
	require.NoError(t, l.Convert(ids.NewV7().String(), now))
	changed, err := l.UpdateProfile(crmlead.ProfilePatch{PhoneE164: ptr("+919811111111")}, ids.NewV7().String(), now.Add(time.Hour))
	require.NoError(t, err)
	require.True(t, changed)
}

// The lead list's "Has a GSTIN" and "Has a drug licence" filters read the flags, so a number recorded
// by hand sets its flag and removing the number clears it.
func TestUpdateProfile_ARegistrationNumberSetsItsFlag(t *testing.T) {
	t.Parallel()
	l, now := handLead(t)
	editor := ids.NewV7().String()

	_, err := l.UpdateProfile(crmlead.ProfilePatch{GSTIN: ptr("27AAPFU0939F1ZV"), DrugLicenceNumbers: ptr("MH-20B-1")}, editor, now.Add(time.Hour))
	require.NoError(t, err)
	require.True(t, l.Profile().HasGst)
	require.True(t, l.Profile().HasDrugLicence)

	_, err = l.UpdateProfile(crmlead.ProfilePatch{GSTIN: ptr(""), DrugLicenceNumbers: ptr("")}, editor, now.Add(2*time.Hour))
	require.NoError(t, err)
	require.False(t, l.Profile().HasGst)
	require.False(t, l.Profile().HasDrugLicence)
}

func TestNewManual_ARegistrationNumberSetsItsFlag(t *testing.T) {
	t.Parallel()
	l, err := crmlead.NewManual(crmlead.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()), crmlead.Profile{
		ContactName: "Mahesh Agarwal", PhoneE164: "+919876543210", Pincode: "411001",
		GSTIN: "27AAPFU0939F1ZV", DrugLicenceNumbers: "MH-20B-1",
	}, ids.NewV7().String(), time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.True(t, l.Profile().HasGst)
	require.True(t, l.Profile().HasDrugLicence)
}
