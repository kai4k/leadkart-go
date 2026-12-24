package companylicence_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/druglicence"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
)

var (
	at     = time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
	author = companylicence.Author{MembershipID: memberid.ID(uuid.NewString())}
)

func day(d int) time.Time { return time.Date(2026, 4, d, 0, 0, 0, 0, time.UTC) }

func fields() companylicence.Fields {
	to := day(20)
	return companylicence.Fields{
		Forms:            []string{"20B", "21B"},
		Number:           "MH-20B-12345",
		IssuingStateCode: "27",
		ValidFrom:        day(10),
		ValidTo:          &to,
	}
}

func newLicence(t *testing.T, f companylicence.Fields) *companylicence.Licence {
	t.Helper()
	l, err := companylicence.New(companylicence.ID(uuid.NewString()), tenancy.ID(uuid.NewString()), f, author, at)
	require.NoError(t, err)
	return l
}

func TestLicence_FieldsAreChecked(t *testing.T) {
	t.Parallel()
	before := day(9)
	for name, tc := range map[string]struct {
		change      func(*companylicence.Fields)
		field, code string
	}{
		"no forms":          {func(f *companylicence.Fields) { f.Forms = nil }, "forms", "required"},
		"unknown form":      {func(f *companylicence.Fields) { f.Forms = []string{"9"} }, "forms", "invalid"},
		"duplicate form":    {func(f *companylicence.Fields) { f.Forms = []string{"25", "25"} }, "forms", "duplicate"},
		"five forms":        {func(f *companylicence.Fields) { f.Forms = []string{"20B", "21B", "20C", "21C", "25"} }, "forms", "invalid"},
		"no number":         {func(f *companylicence.Fields) { f.Number = "" }, "number", "required"},
		"bad number":        {func(f *companylicence.Fields) { f.Number = "abc" }, "number", "invalid"},
		"unknown state":     {func(f *companylicence.Fields) { f.IssuingStateCode = "MH" }, "issuing_state_code", "invalid"},
		"no valid from":     {func(f *companylicence.Fields) { f.ValidFrom = time.Time{} }, "valid_from", "required"},
		"ends before start": {func(f *companylicence.Fields) { f.ValidTo = &before }, "valid_to", "before_valid_from"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := fields()
			tc.change(&f)
			_, err := companylicence.New(companylicence.ID(uuid.NewString()), tenancy.ID(uuid.NewString()), f, author, at)
			require.ErrorIs(t, err, companylicence.ErrInvalid)
			fe, ok := fieldcheck.Of(err)
			require.True(t, ok)
			require.Equal(t, tc.field, fe.Field)
			require.Equal(t, tc.code, fe.Code)

			l := newLicence(t, fields())
			require.ErrorIs(t, l.Edit(f, at), companylicence.ErrInvalid, "an edit is checked the same way")
			require.Equal(t, "MH-20B-12345", l.Number().String())
		})
	}

	l := newLicence(t, fields())
	require.Equal(t, []druglicence.Form{"20B", "21B"}, l.Forms())
	require.True(t, l.Active())
	require.EqualValues(t, 1, l.Version())
}

func TestLicence_ValidOn(t *testing.T) {
	t.Parallel()
	l := newLicence(t, fields())
	require.False(t, l.ValidOn(day(9)))
	require.True(t, l.ValidOn(day(10)))
	require.True(t, l.ValidOn(day(20)))
	require.False(t, l.ValidOn(day(21)))

	require.True(t, l.Deactivate(at))
	require.False(t, l.Deactivate(at), "already inactive")
	require.False(t, l.ValidOn(day(15)))
	require.EqualValues(t, 2, l.Version())

	require.True(t, l.Activate(at))
	require.False(t, l.Activate(at))
	require.True(t, l.ValidOn(day(15)))
	require.EqualValues(t, 3, l.Version())
}

func TestLicence_ExpectVersionRefusesAStaleEdit(t *testing.T) {
	t.Parallel()
	l := newLicence(t, fields())
	require.NoError(t, l.ExpectVersion(1))
	require.NoError(t, l.Edit(fields(), at))
	require.ErrorIs(t, l.ExpectVersion(1), companylicence.ErrVersionConflict)
}
