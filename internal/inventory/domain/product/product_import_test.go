package product_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

func ptr[T any](v T) *T { return &v }

func TestImport_LeavesMissingOptionalFieldsEmpty(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)
	p, err := product.NewImported(id, tid, actor, uuid.Nil, testOrigin(), product.ImportSpec{SKU: "1001", Name: "NEMOCIN 500 INJ", Active: true}, fixedNow)
	require.NoError(t, err)
	require.Equal(t, []string{"dosage_form", "pack_size", "hsn_code", "gst_rate"}, completeness.Fields(p.MissingFields(false)))
	require.Equal(t, []string{"dosage_form", "pack_size", "hsn_code", "gst_rate", "drug_schedule"}, completeness.Fields(p.MissingFields(true)))
	require.Len(t, p.PullEvents(), 1) // Registered only
	_, hasRate := p.GSTRateBps()
	require.False(t, hasRate)
	require.Nil(t, p.OwnBrand())
	require.True(t, p.IsActive())
	require.Equal(t, product.ExpiryAlertThresholdDaysDefault, p.ExpiryAlertThresholdDays())
	require.Equal(t, product.ProductCategoryDefault, p.ProductCategory())
}

func TestImport_MissingFieldsCarryWhatTheyBlock(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)
	p, err := product.NewImported(id, tid, actor, uuid.Nil, testOrigin(), product.ImportSpec{SKU: "1001", Name: "NEMOCIN 500 INJ"}, fixedNow)
	require.NoError(t, err)
	for _, g := range p.MissingFields(false) {
		require.Equal(t, completeness.GapOf(completeness.KindProduct, g.Field), g)
	}
	require.False(t, p.IsActive(), "Active false imports an inactive product")
}

func TestImport_KeepsEveryGivenField(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)
	rateID, classID := ids.NewV7().String(), ids.NewV7().String()
	p, err := product.NewImported(id, tid, actor, uuid.Nil, testOrigin(), product.ImportSpec{
		SKU: "1001", Name: "NEMOCIN 500 INJ", DosageForm: "Injection", PackSize: "1 vial", HSNCode: "30049099",
		GSTRateID: rateID, GSTRateBps: 500, OwnBrand: ptr(true), Active: true, ProductCategory: "Antibiotic",
		Manufacturer: "Nemo Labs", Composition: "Ceftriaxone", DrugScheduleClassID: classID, DefaultSaleRatePaise: 12000,
	}, fixedNow)
	require.NoError(t, err)
	require.Empty(t, p.MissingFields(true))
	bps, ok := p.GSTRateBps()
	require.True(t, ok)
	require.Equal(t, 500, bps)
	require.Equal(t, rateID, p.GSTRateID())
	require.Equal(t, ptr(true), p.OwnBrand())
	require.Equal(t, "1 vial", p.PackSize())
	require.Equal(t, "Antibiotic", p.ProductCategory())
	require.Equal(t, int64(12000), p.DefaultSaleRatePaise())
}

func TestImport_RefusesAMissingOrInvalidRequiredField(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)
	for name, spec := range map[string]product.ImportSpec{
		"no sku":             {Name: "X"},
		"no name":            {SKU: "1001"},
		"invalid hsn":        {SKU: "1001", Name: "X", HSNCode: "30049"},
		"rate without id":    {SKU: "1001", Name: "X", GSTRateBps: 500},
		"rate not a slab":    {SKU: "1001", Name: "X", GSTRateID: ids.NewV7().String(), GSTRateBps: 1200},
		"dosage too long":    {SKU: "1001", Name: "X", DosageForm: strings.Repeat("T", 51)},
		"schedule not uuid":  {SKU: "1001", Name: "X", DrugScheduleClassID: "B"},
		"negative sale rate": {SKU: "1001", Name: "X", DefaultSaleRatePaise: -1},
	} {
		_, err := product.NewImported(id, tid, actor, uuid.Nil, testOrigin(), spec, fixedNow)
		require.ErrorIs(t, err, product.ErrInvalid, name)
	}
}

func TestNew_KeepsSingleCreateStrict(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)
	spec := validSpec()
	spec.HSNCode = ""
	_, err := product.New(id, tid, actor, spec, fixedNow)
	require.ErrorIs(t, err, product.ErrInvalid)
	spec = validSpec()
	spec.DosageForm = ""
	_, err = product.New(id, tid, actor, spec, fixedNow)
	require.ErrorIs(t, err, product.ErrInvalid)
}

func TestNew_HasARateAndNoGaps(t *testing.T) {
	t.Parallel()
	p := freshProduct(t)
	bps, ok := p.GSTRateBps()
	require.True(t, ok)
	require.Equal(t, 500, bps)
	require.Empty(t, p.MissingFields(false))
	require.Equal(t, []string{"drug_schedule"}, completeness.Fields(p.MissingFields(true)))
}

func TestNormaliseImport_DropsInvalidOptionalWithANote(t *testing.T) {
	t.Parallel()
	spec, notes := product.NormaliseImport(product.ImportSpec{SKU: "1001", Name: "X", HSNCode: "30049", DosageForm: strings.Repeat("T", 51)})
	require.Empty(t, spec.HSNCode)
	require.Empty(t, spec.DosageForm)
	require.Equal(t, []completeness.Note{{Field: "dosage_form", Code: "too_long", Original: strings.Repeat("T", 51)}, {Field: "hsn_code", Code: "invalid", Original: "30049"}}, notes)
}

func TestNormaliseImport_EveryOptionalField(t *testing.T) {
	t.Parallel()
	in := product.ImportSpec{
		SKU: " 1001 ", Name: " X ", DosageForm: " Tablet ", PackSize: strings.Repeat("p", 101), HSNCode: " 3004 ",
		GSTRateID: ids.NewV7().String(), GSTRateBps: 1200, ProductCategory: strings.Repeat("c", 65),
		Manufacturer: strings.Repeat("m", 201), Composition: strings.Repeat("x", 1001), DrugScheduleClassID: "H1",
		DefaultSaleRatePaise: -5,
	}
	spec, notes := product.NormaliseImport(in)
	require.Equal(t, " 1001 ", spec.SKU, "required fields are NewImported's to judge")
	require.Equal(t, " X ", spec.Name)
	require.Equal(t, "Tablet", spec.DosageForm)
	require.Equal(t, "3004", spec.HSNCode)
	require.Empty(t, spec.PackSize)
	require.Empty(t, spec.GSTRateID)
	require.Equal(t, 0, spec.GSTRateBps)
	require.Empty(t, spec.ProductCategory)
	require.Empty(t, spec.Manufacturer)
	require.Empty(t, spec.Composition)
	require.Empty(t, spec.DrugScheduleClassID)
	require.Equal(t, int64(0), spec.DefaultSaleRatePaise)
	require.Equal(t, []completeness.Note{
		{Field: "pack_size", Code: "too_long", Original: strings.Repeat("p", 101)},
		{Field: "gst_rate", Code: "invalid", Original: "1200"},
		{Field: "product_category", Code: "too_long", Original: strings.Repeat("c", 65)},
		{Field: "manufacturer", Code: "too_long", Original: strings.Repeat("m", 201)},
		{Field: "composition", Code: "too_long", Original: strings.Repeat("x", 1001)},
		{Field: "drug_schedule", Code: "invalid", Original: "H1"},
		{Field: "default_sale_rate_paise", Code: "invalid", Original: "-5"},
	}, notes)
	id, tid, actor := freshIDs(t)
	_, err := product.NewImported(id, tid, actor, uuid.Nil, testOrigin(), spec, fixedNow)
	require.NoError(t, err, "a normalised spec always imports")
}

func TestNormaliseImport_CleanSpecHasNoNotes(t *testing.T) {
	t.Parallel()
	in := product.ImportSpec{SKU: "1001", Name: "X", HSNCode: "30049099", DosageForm: "Tablet"}
	spec, notes := product.NormaliseImport(in)
	require.Equal(t, in, spec)
	require.Empty(t, notes)
}

func TestFill_SetsOnlyMissingFields(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)
	p := freshProduct(t) // HSN "30049099"
	require.ErrorIs(t, p.Fill(actor, product.Fill{HSNCode: ptr("3003")}, fixedNow), completeness.ErrAlreadySet)
	require.Equal(t, "30049099", p.HSNCode())

	imported, err := product.NewImported(id, tid, actor, uuid.Nil, testOrigin(), product.ImportSpec{SKU: "1001", Name: "X"}, fixedNow)
	require.NoError(t, err)
	later := fixedNow.Add(1)
	require.NoError(t, imported.Fill(actor, product.Fill{HSNCode: ptr(" 3004 "), DosageForm: ptr("Tablet")}, later))
	require.Equal(t, "3004", imported.HSNCode())
	require.Equal(t, "Tablet", imported.DosageForm())
	require.Equal(t, later, imported.UpdatedAt())
	require.Equal(t, []string{"pack_size", "gst_rate"}, completeness.Fields(imported.MissingFields(false)))
	require.ErrorIs(t, imported.Fill(actor, product.Fill{DosageForm: ptr("Capsule")}, later), completeness.ErrAlreadySet)
	require.NoError(t, imported.Fill(actor, product.Fill{DosageForm: ptr("Tablet")}, later), "the same value is no change")
}

func TestFill_NeverClearsAndValidates(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)
	p, err := product.NewImported(id, tid, actor, uuid.Nil, testOrigin(), product.ImportSpec{SKU: "1001", Name: "X"}, fixedNow)
	require.NoError(t, err)
	require.ErrorIs(t, p.Fill(actor, product.Fill{HSNCode: ptr("")}, fixedNow), product.ErrInvalid)
	require.ErrorIs(t, p.Fill(actor, product.Fill{HSNCode: ptr("30049")}, fixedNow), product.ErrInvalid)
	require.ErrorIs(t, p.Fill(actor, product.Fill{PackSize: ptr(strings.Repeat("p", 101))}, fixedNow), product.ErrInvalid)
	// A refused fill changes nothing, not even the fields before the refused one.
	require.ErrorIs(t, p.Fill(actor, product.Fill{DosageForm: ptr("Tablet"), HSNCode: ptr("1")}, fixedNow), product.ErrInvalid)
	require.Empty(t, p.DosageForm())
}

func TestFill_NamesTheFieldsAlreadySet(t *testing.T) {
	t.Parallel()
	_, _, actor := freshIDs(t)
	p := freshProduct(t)
	err := p.Fill(actor, product.Fill{HSNCode: ptr("3003"), PackSize: ptr("1x1")}, fixedNow)
	var set *completeness.AlreadySetError
	require.ErrorAs(t, err, &set)
	require.Equal(t, []string{"pack_size", "hsn_code"}, set.Fields)
}

func TestFill_RecordsAnUpdateNamingTheFilledFields(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)
	p, err := product.NewImported(id, tid, actor, uuid.Nil, testOrigin(), product.ImportSpec{SKU: "1001", Name: "X"}, fixedNow)
	require.NoError(t, err)
	_ = p.PullEvents()
	_, _, filler := freshIDs(t)
	require.ErrorIs(t, p.Fill("", product.Fill{PackSize: ptr("10x10")}, fixedNow), product.ErrInvalid)
	require.NoError(t, p.Fill(filler, product.Fill{PackSize: ptr("10x10")}, fixedNow))
	evs := p.PullEvents()
	require.Len(t, evs, 1)
	ev := evs[0].(product.UpdatedEvent)
	require.Equal(t, filler, ev.ActorID)
	require.Equal(t, []string{"pack_size"}, ev.ChangedFields)
	require.NoError(t, p.Fill(filler, product.Fill{PackSize: ptr("10x10")}, fixedNow))
	require.Empty(t, p.PullEvents(), "a fill that changes nothing records nothing")
}

func TestUpdate_SettingARateFillsTheGap(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)
	p, err := product.NewImported(id, tid, actor, uuid.Nil, testOrigin(), product.ImportSpec{SKU: "1001", Name: "X"}, fixedNow)
	require.NoError(t, err)
	rateID := ids.NewV7().String()
	require.NoError(t, p.Update(actor, product.UpdateSpec{GSTRateBps: ptr(1800), GSTRateID: &rateID}, fixedNow))
	bps, ok := p.GSTRateBps()
	require.True(t, ok)
	require.Equal(t, 1800, bps)
	require.NotContains(t, completeness.Fields(p.MissingFields(false)), "gst_rate")
}

// Imports run as a member of the company or as LeadKart staff inside operator scope (ADR 0080,
// preflight H1): exactly one of the two is the author.
func TestImport_RecordsExactlyOneAuthor(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)
	operator := uuid.New()
	spec := product.ImportSpec{SKU: "1001", Name: "X"}

	byMember, err := product.NewImported(id, tid, actor, uuid.Nil, testOrigin(), spec, fixedNow)
	require.NoError(t, err)
	require.Equal(t, actor, byMember.CreatedBy())
	require.Equal(t, uuid.Nil, byMember.OperatorPersonID())

	byStaff, err := product.NewImported(id, tid, "", operator, testOrigin(), spec, fixedNow)
	require.NoError(t, err)
	require.True(t, byStaff.CreatedBy().IsZero())
	require.Equal(t, operator, byStaff.OperatorPersonID())

	_, err = product.NewImported(id, tid, actor, operator, testOrigin(), spec, fixedNow)
	require.ErrorIs(t, err, product.ErrInvalid, "two authors")
	_, err = product.NewImported(id, tid, "", uuid.Nil, testOrigin(), spec, fixedNow)
	require.ErrorIs(t, err, product.ErrInvalid, "no author")
}

// A product made by hand records its creator too (H1: every row has exactly one author).
func TestNew_RecordsTheCreator(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)
	p, err := product.New(id, tid, actor, validSpec(), fixedNow)
	require.NoError(t, err)
	require.Equal(t, actor, p.CreatedBy())
	require.Equal(t, uuid.Nil, p.OperatorPersonID())
}

// A dropped value holding U+0000 is invalid_characters and never quoted (completeness.DroppedNote).
func TestNormaliseImport_ANULIsNeverQuoted(t *testing.T) {
	t.Parallel()
	_, notes := product.NormaliseImport(product.ImportSpec{SKU: "1001", Name: "X", HSNCode: "3004\x009", DosageForm: "Tab\x00let",
		DrugScheduleClassID: "H\x00"})
	require.Equal(t, []completeness.Note{{Field: "dosage_form", Code: "invalid_characters"}, {Field: "hsn_code", Code: "invalid_characters"},
		{Field: "drug_schedule", Code: "invalid_characters"}}, notes)
}

func TestProduct_NewAndNewImportedRecordRegistered(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)

	manual, err := product.New(id, tid, actor, validSpec(), fixedNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	evs := manual.PullEvents()
	reg, ok := evs[0].(product.Registered)
	if len(evs) != 1 || !ok || reg.Source != product.SourceManual || reg.ProductID != id || reg.ActorID != actor {
		t.Fatalf("manual events: %#v", evs)
	}
	if _, has := manual.Origin(); has || reg.Origin != (bulkimport.Origin{}) {
		t.Fatal("a product made by hand has no origin")
	}

	origin := testOrigin()
	imported, err := product.NewImported(id, tid, actor, uuid.Nil, origin, product.ImportSpec{SKU: "1001", Name: "X"}, fixedNow)
	if err != nil {
		t.Fatalf("NewImported: %v", err)
	}
	evs = imported.PullEvents()
	reg, ok = evs[0].(product.Registered)
	if len(evs) != 1 || !ok || reg.Source != product.SourceImport || reg.Origin != origin {
		t.Fatalf("imported events: %#v", evs)
	}
	if got, has := imported.Origin(); !has || got != origin {
		t.Fatalf("origin: %v %v", got, has)
	}
}

func TestNewImported_RefusesAProductWithoutAnOrigin(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)
	_, err := product.NewImported(id, tid, actor, uuid.Nil, bulkimport.Origin{}, product.ImportSpec{SKU: "1001", Name: "X"}, fixedNow)
	if !errors.Is(err, product.ErrInvalid) {
		t.Fatalf("err: %v", err)
	}
}
