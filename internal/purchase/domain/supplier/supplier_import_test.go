package supplier_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

func manufacturerWithoutLicences() supplier.NewInput {
	return input(supplier.Details{Name: "Medisun Labs", Kind: supplier.KindManufacturer, StateCode: "27"})
}

func TestNewImported_ManufacturerWithoutLicencesIsIncomplete(t *testing.T) {
	t.Parallel()
	s, err := supplier.NewImported(manufacturerWithoutLicences())
	require.NoError(t, err)
	require.Equal(t, []string{"drug_licence", "mfg_licence"}, completeness.Fields(s.MissingFields()))
	require.Empty(t, s.PullEvents(), "an import records no event: one integration event per chunk")
	require.True(t, s.IsActive())
}

func TestNewImported_GapsBlockNothing(t *testing.T) {
	t.Parallel()
	s, err := supplier.NewImported(manufacturerWithoutLicences())
	require.NoError(t, err)
	for _, g := range s.MissingFields() {
		require.Empty(t, g.Blocks, g.Field)
	}
}

func TestNewImported_OnlyAManufacturerMissesLicences(t *testing.T) {
	t.Parallel()
	for _, k := range []supplier.Kind{supplier.KindSupplier, supplier.KindPacking, supplier.KindOther} {
		in := manufacturerWithoutLicences()
		in.Details.Kind = k
		s, err := supplier.NewImported(in)
		require.NoError(t, err, k)
		require.Empty(t, s.MissingFields(), k)
	}
	full, err := supplier.NewImported(input(manufacturer()))
	require.NoError(t, err)
	require.Empty(t, full.MissingFields(), "a manufacturer with both licences is complete")
}

func TestNewImported_OneMissingLicenceIsOneGap(t *testing.T) {
	t.Parallel()
	d := manufacturer()
	d.MfgLicence = ""
	s, err := supplier.NewImported(input(d))
	require.NoError(t, err)
	require.Equal(t, []string{"mfg_licence"}, completeness.Fields(s.MissingFields()))
}

func TestNewImported_StateStaysRequired(t *testing.T) {
	t.Parallel()
	in := manufacturerWithoutLicences()
	in.Details.StateCode = ""
	_, err := supplier.NewImported(in)
	require.ErrorIs(t, err, supplier.ErrInvalid, "a supplier with neither a GSTIN nor a state is to fix (Ruling 12)")
}

func TestNewImported_ExactlyOneAuthor(t *testing.T) {
	t.Parallel()
	operator := uuid.New()

	byOperator := manufacturerWithoutLicences()
	byOperator.Actor, byOperator.Operator = "", operator
	s, err := supplier.NewImported(byOperator)
	require.NoError(t, err, "LeadKart staff import inside operator scope without a membership (H1)")
	require.Equal(t, operator, s.OperatorPersonID())
	require.True(t, s.CreatedBy().IsZero())

	both := manufacturerWithoutLicences()
	both.Operator = operator
	_, err = supplier.NewImported(both)
	require.ErrorIs(t, err, supplier.ErrInvalid)
	require.ErrorIs(t, err, completeness.ErrAuthor)

	neither := manufacturerWithoutLicences()
	neither.Actor = ""
	_, err = supplier.NewImported(neither)
	require.ErrorIs(t, err, completeness.ErrAuthor)
}

func TestNew_ManufacturerStillNeedsLicences(t *testing.T) {
	t.Parallel()
	_, err := supplier.New(manufacturerWithoutLicences())
	require.ErrorIs(t, err, supplier.ErrLicenceRequired)
}

func TestNew_RefusesAnOperatorAuthor(t *testing.T) {
	t.Parallel()
	in := input(manufacturer())
	in.Operator = uuid.New()
	_, err := supplier.New(in)
	require.ErrorIs(t, err, supplier.ErrInvalid, "a supplier made by hand has a member author only")
}

func TestKind_SupplierIsValid(t *testing.T) {
	t.Parallel()
	require.True(t, supplier.KindSupplier.IsValid())
	require.Equal(t, supplier.Kind("supplier"), supplier.KindSupplier)
	s, err := supplier.New(input(supplier.Details{Name: "Trade House", Kind: supplier.KindSupplier, StateCode: "27"}))
	require.NoError(t, err, "a trading supplier needs no licence")
	require.Empty(t, s.MissingFields())
}

func TestUpdate_ImportedManufacturerKeepsItsMissingLicences(t *testing.T) {
	t.Parallel()
	s, err := supplier.NewImported(manufacturerWithoutLicences())
	require.NoError(t, err)
	d := s.Details()
	d.Phone = "+91 98765 43210"
	require.NoError(t, s.Update(d, now), "missing licences never block editing other details (Ruling 12)")
	require.Equal(t, "+91 98765 43210", s.Details().Phone)

	d.DrugLicence = "MH-W-22B-12345"
	require.NoError(t, s.Update(d, now))
	require.Equal(t, []string{"mfg_licence"}, completeness.Fields(s.MissingFields()))
}

func TestUpdate_ALicenceHeldIsNeverCleared(t *testing.T) {
	t.Parallel()
	s, err := supplier.New(input(manufacturer()))
	require.NoError(t, err)
	d := s.Details()
	d.MfgLicence = ""
	require.ErrorIs(t, s.Update(d, now), supplier.ErrLicenceRequired)
	require.Equal(t, "MFG/KA/123", s.Details().MfgLicence)
}

func TestUpdate_BecomingAManufacturerNeedsTheLicences(t *testing.T) {
	t.Parallel()
	s, err := supplier.New(input(supplier.Details{Name: "Trade House", Kind: supplier.KindSupplier, StateCode: "27"}))
	require.NoError(t, err)
	d := s.Details()
	d.Kind = supplier.KindManufacturer
	require.ErrorIs(t, s.Update(d, now), supplier.ErrLicenceRequired)
}

func TestPresence_JudgesARowByTheSameRule(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{"drug_licence", "mfg_licence"},
		completeness.Fields(supplier.Presence{Kind: supplier.KindManufacturer}.MissingFields()))
	require.Empty(t, supplier.Presence{Kind: supplier.KindSupplier}.MissingFields())
	require.Equal(t, []string{"drug_licence", "mfg_licence"}, supplier.GapFields())
}

func TestUnmarshalFromDB_KeepsTheOperator(t *testing.T) {
	t.Parallel()
	op := uuid.New()
	s := supplier.UnmarshalFromDB(supplier.Snapshot{ID: "x", OperatorPersonID: op, CreatedBy: membership.ID("")})
	require.Equal(t, op, s.OperatorPersonID())
}
