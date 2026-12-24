package supplier_test

import (
	"errors"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

var now = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

func input(d supplier.Details) supplier.NewInput {
	return supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tenancy.ID(ids.NewV7().String()),
		Actor: memberid.ID(ids.NewV7().String()), Details: d, Now: now}
}

func manufacturer() supplier.Details {
	return supplier.Details{Name: "  Sun Remedies  ", Kind: supplier.KindManufacturer, GSTIN: "29AAACP1234C1Z5",
		PaymentTermsDays: 30, DrugLicence: "KA-W-22B-12345", MfgLicence: "MFG/KA/123"}
}

func TestNew_GSTINFixesStateAndPAN(t *testing.T) {
	t.Parallel()
	s, err := supplier.New(input(manufacturer()))
	require.NoError(t, err)
	d := s.Details()
	require.Equal(t, "Sun Remedies", d.Name)
	require.Equal(t, "29", d.StateCode)
	require.Equal(t, "AAACP1234C", d.PAN)
	require.True(t, s.IsActive())
	require.Len(t, s.PullEvents(), 1)
	require.Empty(t, s.PullEvents(), "events drain once")
}

func TestNew_Refusals(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*supplier.Details){
		"no name":                    func(d *supplier.Details) { d.Name = " " },
		"unknown kind":               func(d *supplier.Details) { d.Kind = "broker" },
		"bad gstin":                  func(d *supplier.Details) { d.GSTIN = "29AAACP1234C1Z" },
		"pan of another entity":      func(d *supplier.Details) { d.PAN = "AAACQ9999Z" },
		"state against the gstin":    func(d *supplier.Details) { d.StateCode = "09" },
		"terms over a year":          func(d *supplier.Details) { d.PaymentTermsDays = 400 },
		"unknown msme category":      func(d *supplier.Details) { d.MSMECategory = "huge" },
		"no gstin and no state code": func(d *supplier.Details) { d.GSTIN = "" },
	} {
		d := manufacturer()
		mutate(&d)
		_, err := supplier.New(input(d))
		require.ErrorIs(t, err, supplier.ErrInvalid, name)
	}
}

func TestNew_ManufacturerNeedsBothLicences(t *testing.T) {
	t.Parallel()
	d := manufacturer()
	d.MfgLicence = ""
	_, err := supplier.New(input(d))
	require.ErrorIs(t, err, supplier.ErrLicenceRequired)

	d.DrugLicence = ""
	_, err = supplier.New(input(d))
	var refused *supplier.LicenceRequiredError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, []string{"drug_licence", "mfg_licence"}, refused.Fields, "every missing licence is named")

	d = manufacturer()
	d.Kind, d.DrugLicence, d.MfgLicence = supplier.KindPacking, "", ""
	_, err = supplier.New(input(d))
	require.NoError(t, err, "a packing-material maker needs no drug licence")
}

func TestStateCodeWithoutGSTIN(t *testing.T) {
	t.Parallel()
	d := supplier.Details{Name: "Carton Co", Kind: supplier.KindPacking, StateCode: "27"}
	s, err := supplier.New(input(d))
	require.NoError(t, err)
	require.Equal(t, "27", s.Details().StateCode)
}

func TestDeactivateReactivate(t *testing.T) {
	t.Parallel()
	s, err := supplier.New(input(manufacturer()))
	require.NoError(t, err)
	s.PullEvents()
	require.ErrorIs(t, s.Reactivate(now), supplier.ErrAlreadyActive)
	require.NoError(t, s.Deactivate(now))
	require.False(t, s.IsActive())
	require.ErrorIs(t, s.Deactivate(now), supplier.ErrAlreadyInactive)
	require.NoError(t, s.Reactivate(now))
	require.EqualValues(t, 2, s.Version())
	require.Len(t, s.PullEvents(), 2)
}

func TestUpdateKeepsTheWholeValidated(t *testing.T) {
	t.Parallel()
	s, err := supplier.New(input(manufacturer()))
	require.NoError(t, err)
	d := manufacturer()
	d.Name = ""
	require.ErrorIs(t, s.Update(d, now), supplier.ErrInvalid)
	require.Equal(t, "Sun Remedies", s.Details().Name, "a refused update changes nothing")
	d = manufacturer()
	d.Name = "Sun Remedies Ltd"
	require.NoError(t, s.Update(d, now))
	require.Equal(t, "Sun Remedies Ltd", s.Details().Name)
}

func TestMSMEDueDateCap(t *testing.T) {
	t.Parallel()
	require.True(t, supplier.MSMEMicro.DueDateCapped())
	require.True(t, supplier.MSMESmall.DueDateCapped())
	require.False(t, supplier.MSMEMedium.DueDateCapped())
	require.False(t, supplier.MSMENone.DueDateCapped())
}

// anOrigin is the origin of an imported supplier: a fresh import and a key no other supplier carries.
func anOrigin() bulkimport.Origin {
	return bulkimport.Origin{ImportID: uuid.New(), SourceKey: uuid.NewString()}
}

func manufacturerWithoutLicences() supplier.NewInput {
	return input(supplier.Details{Name: "Medisun Labs", Kind: supplier.KindManufacturer, StateCode: "27"})
}

func TestNewImported_ManufacturerWithoutLicencesIsIncomplete(t *testing.T) {
	t.Parallel()
	s, err := supplier.NewImported(manufacturerWithoutLicences(), anOrigin())
	require.NoError(t, err)
	require.Equal(t, []string{"drug_licence", "mfg_licence"}, completeness.Fields(s.MissingFields()))
	require.Len(t, s.PullEvents(), 1, "the Registered event, which the adapter batches into one per chunk")
	require.True(t, s.IsActive())
}

// The licences a kind needs follow the drug trade (controller ruling c2): a manufacturer holds its
// manufacturing and its drug (sale) licence, a trading supplier its wholesale drug licence, a packing
// or other supplier none. A missing one blocks receiving goods from the supplier.
func TestNewImported_GapsByKindBlockReceivingGoods(t *testing.T) {
	t.Parallel()
	receiving := []completeness.Action{completeness.ActionReceivingGoods}
	for _, tc := range []struct {
		kind supplier.Kind
		want []completeness.Gap
	}{
		{supplier.KindManufacturer, []completeness.Gap{{Field: "drug_licence", Blocks: receiving}, {Field: "mfg_licence", Blocks: receiving}}},
		{supplier.KindSupplier, []completeness.Gap{{Field: "drug_licence", Blocks: receiving}}},
		{supplier.KindPacking, nil},
		{supplier.KindOther, nil},
	} {
		in := manufacturerWithoutLicences()
		in.Details.Kind = tc.kind
		s, err := supplier.NewImported(in, anOrigin())
		require.NoError(t, err, tc.kind)
		require.Equal(t, tc.want, s.MissingFields(), tc.kind)
	}
}

func TestNewImported_ATraderWithItsDrugLicenceIsComplete(t *testing.T) {
	t.Parallel()
	s, err := supplier.NewImported(input(trader()), anOrigin())
	require.NoError(t, err)
	require.Empty(t, s.MissingFields(), "a trader needs no manufacturing licence")
	full, err := supplier.NewImported(input(manufacturer()), anOrigin())
	require.NoError(t, err)
	require.Empty(t, full.MissingFields(), "a manufacturer with both licences is complete")
}

func trader() supplier.Details {
	return supplier.Details{Name: "Trade House", Kind: supplier.KindSupplier, StateCode: "27", DrugLicence: "MH-W-20B-54321"}
}

// RequireLicencesToReceive is the goods-receipt guard: the first licence a medicine line needs and the
// supplier lacks, as the one missing_field problem naming the supplier.
func TestRequireLicencesToReceive(t *testing.T) {
	t.Parallel()
	maker := manufacturer()
	maker.DrugLicence = ""
	for _, tc := range []struct {
		name  string
		d     supplier.Details
		field string
	}{
		{"a manufacturer without its drug licence", maker, "drug_licence"},
		{"a trader without its drug licence", supplier.Details{Name: "Trade House", Kind: supplier.KindSupplier, StateCode: "27"}, "drug_licence"},
		{"a packing supplier holds no licence (it delivers no medicine: Kind.SuppliesMedicine)", supplier.Details{Name: "Box Co", Kind: supplier.KindPacking, StateCode: "27"}, ""},
		{"a trader with its licence", trader(), ""},
		{"a manufacturer with both", manufacturer(), ""},
	} {
		s, err := supplier.NewImported(input(tc.d), anOrigin())
		require.NoError(t, err, tc.name)
		err = s.RequireLicencesToReceive()
		if tc.field == "" {
			require.NoError(t, err, tc.name)
			continue
		}
		m, ok := errors.AsType[*completeness.MissingError](err)
		require.True(t, ok, tc.name)
		require.Equal(t, completeness.MissingError{Kind: completeness.KindSupplier, RecordID: s.ID().String(),
			RecordName: s.Details().Name, Field: tc.field, Action: completeness.ActionReceivingGoods}, *m, tc.name)
	}
	noMfg := manufacturer()
	noMfg.MfgLicence = ""
	s, err := supplier.NewImported(input(noMfg), anOrigin())
	require.NoError(t, err)
	m, ok := errors.AsType[*completeness.MissingError](s.RequireLicencesToReceive())
	require.True(t, ok)
	require.Equal(t, "mfg_licence", m.Field)
}

func TestNewImported_OneMissingLicenceIsOneGap(t *testing.T) {
	t.Parallel()
	d := manufacturer()
	d.MfgLicence = ""
	s, err := supplier.NewImported(input(d), anOrigin())
	require.NoError(t, err)
	require.Equal(t, []string{"mfg_licence"}, completeness.Fields(s.MissingFields()))
}

func TestNewImported_WithoutAStateLandsIncompleteAndCannotPurchase(t *testing.T) {
	t.Parallel()
	in := input(trader())
	in.Details.StateCode = ""
	s, err := supplier.NewImported(in, anOrigin())
	require.NoError(t, err, "a supplier with neither a GSTIN nor a state lands incomplete (owner 2026-12-14)")
	require.Equal(t, []completeness.Gap{{Field: "state", Blocks: []completeness.Action{completeness.ActionPurchasing}}}, s.MissingFields())
	require.NoError(t, s.RequireLicencesToReceive(), "the state is no licence: goods may still come in")
	gap, ok := errors.AsType[*completeness.MissingError](s.RequireStateToPurchase())
	require.True(t, ok)
	require.Equal(t, completeness.MissingError{Kind: completeness.KindSupplier, RecordID: s.ID().String(), RecordName: "Trade House",
		Field: "state", Action: completeness.ActionPurchasing}, *gap)

	in.Details.StateCode = "77"
	_, err = supplier.NewImported(in, anOrigin())
	require.ErrorIs(t, err, supplier.ErrInvalid, "a state that is not one is wrong, not missing")
}

func TestNew_AStateStaysRequiredByHand(t *testing.T) {
	t.Parallel()
	d := trader()
	d.StateCode = ""
	_, err := supplier.New(input(d))
	require.ErrorIs(t, err, supplier.ErrInvalid)
	s, err := supplier.New(input(trader()))
	require.NoError(t, err)
	require.NoError(t, s.RequireStateToPurchase())
}

func TestUpdate_AMissingStateMayStayMissingButAStateHeldIsNeverCleared(t *testing.T) {
	t.Parallel()
	in := input(trader())
	in.Details.StateCode = ""
	s, err := supplier.NewImported(in, anOrigin())
	require.NoError(t, err)
	d := s.Details()
	d.Phone = "+91 98765 43210"
	require.NoError(t, s.Update(d, now), "a missing state never blocks editing other details")
	d.StateCode = "27"
	require.NoError(t, s.Update(d, now))
	require.Empty(t, s.MissingFields())
	d.StateCode = ""
	require.ErrorIs(t, s.Update(d, now), supplier.ErrInvalid)
	require.Equal(t, "27", s.Details().StateCode)
}

func TestNewImported_ExactlyOneAuthor(t *testing.T) {
	t.Parallel()
	operator := uuid.New()

	byOperator := manufacturerWithoutLicences()
	byOperator.Actor, byOperator.Operator = "", operator
	s, err := supplier.NewImported(byOperator, anOrigin())
	require.NoError(t, err, "LeadKart staff import inside operator scope without a membership (H1)")
	require.Equal(t, operator, s.OperatorPersonID())
	require.True(t, s.CreatedBy().IsZero())

	both := manufacturerWithoutLicences()
	both.Operator = operator
	_, err = supplier.NewImported(both, anOrigin())
	require.ErrorIs(t, err, supplier.ErrInvalid)
	require.ErrorIs(t, err, completeness.ErrAuthor)

	neither := manufacturerWithoutLicences()
	neither.Actor = ""
	_, err = supplier.NewImported(neither, anOrigin())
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
	require.Equal(t, supplier.KindSupplier, supplier.Kind("supplier"))
	s, err := supplier.New(input(trader()))
	require.NoError(t, err, "a trading supplier needs its drug licence only")
	require.Empty(t, s.MissingFields())
	_, err = supplier.New(input(supplier.Details{Name: "Trade House", Kind: supplier.KindSupplier, StateCode: "27"}))
	require.ErrorIs(t, err, supplier.ErrLicenceRequired, "made by hand, a trader brings its drug licence")
}

func TestUpdate_ImportedManufacturerKeepsItsMissingLicences(t *testing.T) {
	t.Parallel()
	s, err := supplier.NewImported(manufacturerWithoutLicences(), anOrigin())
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
	s, err := supplier.New(input(trader()))
	require.NoError(t, err)
	d := s.Details()
	d.Kind = supplier.KindManufacturer
	require.ErrorIs(t, s.Update(d, now), supplier.ErrLicenceRequired, "the manufacturing licence the kind now needs")
	d.MfgLicence = "MFG/MH/77"
	require.NoError(t, s.Update(d, now))
}

func TestUpdate_AnImportedTraderKeepsItsMissingDrugLicence(t *testing.T) {
	t.Parallel()
	s, err := supplier.NewImported(input(supplier.Details{Name: "Trade House", Kind: supplier.KindSupplier, StateCode: "27"}), anOrigin())
	require.NoError(t, err)
	d := s.Details()
	d.Phone = "+91 98765 43210"
	require.NoError(t, s.Update(d, now))
	require.Equal(t, []string{"drug_licence"}, completeness.Fields(s.MissingFields()))
}

func TestPresence_JudgesARowByTheSameRule(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{"drug_licence", "mfg_licence"},
		completeness.Fields(supplier.Presence{Kind: supplier.KindManufacturer, StateCode: "27"}.MissingFields()))
	require.Equal(t, []string{"drug_licence"}, completeness.Fields(supplier.Presence{Kind: supplier.KindSupplier, StateCode: "27"}.MissingFields()))
	require.Empty(t, supplier.Presence{Kind: supplier.KindPacking, StateCode: "27"}.MissingFields())
	require.Equal(t, []string{"state", "drug_licence"}, completeness.Fields(supplier.Presence{Kind: supplier.KindSupplier, StateCode: ""}.MissingFields()))
	require.Equal(t, []string{"state", "drug_licence", "mfg_licence"}, supplier.GapFields())
}

func TestUnmarshalFromDB_KeepsTheOperator(t *testing.T) {
	t.Parallel()
	op := uuid.New()
	s := supplier.UnmarshalFromDB(supplier.Snapshot{ID: "x", OperatorPersonID: op, CreatedBy: memberid.ID("")})
	require.Equal(t, op, s.OperatorPersonID())
}

// A packing or other supplier delivers no medicine; the goods receipt refuses its medicine line.
func TestKind_SuppliesMedicine(t *testing.T) {
	t.Parallel()
	for kind, want := range map[supplier.Kind]bool{supplier.KindManufacturer: true, supplier.KindSupplier: true,
		supplier.KindPacking: false, supplier.KindOther: false} {
		require.Equal(t, want, kind.SuppliesMedicine(), kind)
	}
}

// Create and edit refuse by the same per-kind rule the gaps are judged on, naming every licence missing
// (a typed error: the form marks each field without reading the message).
func TestNew_RefusesTheLicenceItsKindNeedsByTheGapRule(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		d      supplier.Details
		fields []string
	}{
		{"a trader without its drug licence", supplier.Details{Name: "Trade House", Kind: supplier.KindSupplier, StateCode: "27"}, []string{"drug_licence"}},
		{"a manufacturer without its manufacturing licence", func() supplier.Details { d := manufacturer(); d.MfgLicence = ""; return d }(), []string{"mfg_licence"}},
		{"a manufacturer without both", supplier.Details{Name: "Medisun Labs", Kind: supplier.KindManufacturer, StateCode: "27"}, []string{"drug_licence", "mfg_licence"}},
	} {
		_, err := supplier.New(input(tc.d))
		require.ErrorIs(t, err, supplier.ErrLicenceRequired, tc.name)
		lre, ok := errors.AsType[*supplier.LicenceRequiredError](err)
		require.True(t, ok, tc.name)
		require.Equal(t, tc.fields, lre.Fields, tc.name)
	}
	_, err := supplier.New(input(supplier.Details{Name: "Box Co", Kind: supplier.KindPacking, StateCode: "27"}))
	require.NoError(t, err, "a packing supplier needs no licence")
}

// A manufacturer is the maker of what it delivers; any other supplier's receipt line names the maker
// printed on the batch.
func TestBatchMaker(t *testing.T) {
	t.Parallel()
	maker, err := supplier.New(input(manufacturer()))
	require.NoError(t, err)
	name, licence := maker.BatchMaker("Other Labs", "MFG/XX/1")
	require.Equal(t, [2]string{"Sun Remedies", "MFG/KA/123"}, [2]string{name, licence})
	tr, err := supplier.New(input(trader()))
	require.NoError(t, err)
	name, licence = tr.BatchMaker("Cipla Ltd", "MFG/GJ/777")
	require.Equal(t, [2]string{"Cipla Ltd", "MFG/GJ/777"}, [2]string{name, licence})
}

func TestNewImported_RecordsRegisteredFromImport(t *testing.T) {
	t.Parallel()
	o := anOrigin()
	s, err := supplier.NewImported(input(manufacturer()), o)
	require.NoError(t, err)
	require.Equal(t, &o, s.Origin())
	require.Equal(t, []supplier.Event{supplier.Registered{SupplierID: s.ID(), TenantID: s.TenantID(),
		Source: supplier.SourceImport, Origin: &o, Kind: supplier.KindManufacturer, At: now}}, s.PullEvents())
}

func TestNewImported_RefusesAnOriginNoKeyCanHold(t *testing.T) {
	t.Parallel()
	for name, o := range map[string]bulkimport.Origin{
		"no import": {SourceKey: "S1"},
		"no key":    {ImportID: uuid.New()},
		"a NUL key": {ImportID: uuid.New(), SourceKey: "S\x001"},
	} {
		_, err := supplier.NewImported(input(manufacturer()), o)
		require.ErrorIs(t, err, supplier.ErrInvalid, name)
	}
}
