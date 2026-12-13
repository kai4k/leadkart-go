package command_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product/producttest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// catalogPolicy is the company lists the catalogue import reads: an active 5% rate, a retired 12%
// rate, and two drug schedule classes (one made inactive) under mode.
func catalogPolicy(mode string) (policytest.Reader, string, string) {
	five, classH := uuid.NewString(), uuid.NewString()
	p := commercepolicy.Default()
	p.Tax.GSTRates = []commercepolicy.GSTRate{
		{ID: five, RateBps: 500, Label: "GST 5%", ConfirmedBy: "CA", ConfirmedOn: "2026-10-30", Active: true},
		{ID: uuid.NewString(), RateBps: 1200, Label: "GST 12%", ConfirmedBy: "CA", ConfirmedOn: "2026-10-30", Active: false},
	}
	p.DrugSchedule = commercepolicy.DrugSchedule{Mode: mode, Classes: []commercepolicy.ScheduleClass{
		{ID: classH, Label: "Schedule H", Active: true},
		{ID: uuid.NewString(), Label: "Schedule X", Active: false},
	}}
	return policytest.Reader{Value: commercepolicy.Versioned{Version: 2, Policy: p}}, five, classH
}

type productWorld struct {
	h         command.ImportProductsHandler
	products  *producttest.FakeRepository
	suppliers *fakeSuppliers
	events    *fakeEvents
	tid       tenant.ID
	actor     bulkimport.Actor
	fiveRate  string
	scheduleH string
}

func newProductWorld(t *testing.T, mode string, suppliers ...command.SupplierFact) productWorld {
	t.Helper()
	pol, five, classH := catalogPolicy(mode)
	w := productWorld{products: newFakeProductRepo(), suppliers: newFakeSuppliers(suppliers...), events: &fakeEvents{}, tid: newTenantID(t),
		actor: bulkimport.Actor{MembershipID: uuid.MustParse(newMembershipID(t).String())}, fiveRate: five, scheduleH: classH}
	w.h = command.NewImportProductsHandler(&fakeUoW{}, w.products, pol, w.suppliers, newFakeHeldRows(), w.events,
		func() time.Time { return fixedNow }, testNewProductID, uuid.New)
	return w
}

func (w productWorld) run(t *testing.T, dryRun bool, assume map[bulkimport.Kind][]string, rows ...command.ImportProductRow) bulkimport.LandingResult {
	t.Helper()
	res, err := w.h.Handle(t.Context(), command.ImportProductsCommand{
		TenantID: w.tid, Actor: w.actor, CommandID: uuid.New(),
		Request: bulkimport.LandingRequest[command.ImportProductRow]{DryRun: dryRun, ImportID: uuid.New(), FileName: "nemo.xlsx", LastChunk: true, AssumeKeys: assume, Rows: rows},
	})
	require.NoError(t, err)
	require.Len(t, res.Rows, len(rows))
	return res
}

func (w productWorld) commit(t *testing.T, rows ...command.ImportProductRow) bulkimport.LandingResult {
	t.Helper()
	return w.run(t, false, nil, rows...)
}

// productRow is a complete product row (HSN, dosage form and pack size present) changed by opts.
func productRow(key, name string, opts ...func(*command.ImportProductRow)) command.ImportProductRow {
	r := command.ImportProductRow{Key: key, Name: name, HSNCode: "3004", DosageForm: "Injection", PackSize: "1 vial"}
	for _, o := range opts {
		o(&r)
	}
	return r
}

func gst(v string) func(*command.ImportProductRow) {
	return func(r *command.ImportProductRow) { r.GSTPercent = v }
}
func sku(v string) func(*command.ImportProductRow) {
	return func(r *command.ImportProductRow) { r.SKU = v }
}
func schedule(v string) func(*command.ImportProductRow) {
	return func(r *command.ImportProductRow) { r.DrugSchedule = v }
}
func maker(name, key string) func(*command.ImportProductRow) {
	return func(r *command.ImportProductRow) { r.Manufacturer, r.ManufacturerKey = name, key }
}

func fieldsOf(l bulkimport.Landed) []string { return completeness.Fields(l.MissingFields) }

func (w productWorld) stored(t *testing.T, id string) *product.Product {
	t.Helper()
	p, err := w.products.GetByID(t.Context(), w.tid, product.ID(id))
	require.NoError(t, err)
	return p
}

func TestImportProducts_GSTRateMatching(t *testing.T) {
	t.Parallel()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
	res := w.commit(t,
		productRow("1001", "NEMOCIN 500 INJ", gst("5")),
		productRow("1002", "OLDCIN", gst("12")),
		productRow("1003", "NOCIN", gst("18")),
		productRow("1004", "BADCIN", gst("five")))
	require.Equal(t, bulkimport.StateCreated, res.Rows[0].State) // with HSN, form and pack present
	require.Equal(t, bulkimport.StateIncomplete, res.Rows[1].State)
	require.Contains(t, fieldsOf(res.Rows[1]), "gst_rate")
	require.Equal(t, []completeness.Note{{Field: "gst_rate", Code: "gst_rate_not_active", Original: "12"}}, res.Rows[1].Notes)
	require.Equal(t, []completeness.Note{{Field: "gst_rate", Code: "gst_rate_not_active", Original: "18"}}, res.Rows[2].Notes, "no rate of that percent")
	require.Equal(t, []completeness.Note{{Field: "gst_rate", Code: "invalid", Original: "five"}}, res.Rows[3].Notes)

	p := w.stored(t, res.Rows[0].ID)
	bps, ok := p.GSTRateBps()
	require.True(t, ok)
	require.Equal(t, 500, bps)
	require.Equal(t, w.fiveRate, p.GSTRateID())
}

func TestImportProducts_SKUClash(t *testing.T) {
	t.Parallel()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
	held := seedProduct(t, w.products, w.tid, newMembershipID(t), "NEM500")
	res := w.commit(t,
		productRow("1001", "NEMOCIN 500 INJ", sku("nem500")),
		productRow("1002", "NO SKU", gst("5")),
		productRow("1003", "SAME SKU TWICE", sku("TWIN"), gst("5")),
		productRow("1004", "SAME SKU AGAIN", sku("twin")),
		productRow(strings.Repeat("K", 65), "KEY TOO LONG FOR A SKU"))
	require.Equal(t, []bulkimport.State{"to_fix", "created", "created", "to_fix", "to_fix"}, states(res))
	require.Equal(t, bulkimport.Reason{Code: "clashes_with", Field: "sku", RecordID: held.ID().String()}, res.Rows[0].Reasons[0])
	require.Equal(t, "1002", w.stored(t, res.Rows[1].ID).SKU(), "the SKU is the source key when the row has none")
	require.Equal(t, bulkimport.Reason{Code: "clashes_with", Field: "sku", Ref: &bulkimport.Ref{Kind: "products", SourceKey: "1003"}, RecordID: res.Rows[2].ID},
		res.Rows[3].Reasons[0], "the first row of the chunk holds it")
	require.Equal(t, bulkimport.Reason{Code: "too_long", Field: "sku"}, res.Rows[4].Reasons[0], "preflight m13")
}

func TestImportProducts_DrugScheduleMissingInRequiredMode(t *testing.T) {
	t.Parallel()
	w := newProductWorld(t, commercepolicy.DrugScheduleRequired)
	res := w.commit(t,
		productRow("1001", "BLANK", gst("5")),
		productRow("1002", "MATCHED", gst("5"), schedule("schedule h")),
		productRow("1003", "UNKNOWN CLASS", gst("5"), schedule("Schedule Z")),
		productRow("1004", "INACTIVE CLASS", gst("5"), schedule("Schedule X")))
	require.Equal(t, []bulkimport.State{"incomplete", "created", "incomplete", "incomplete"}, states(res))
	require.Equal(t, []string{"drug_schedule"}, fieldsOf(res.Rows[0]))
	require.Equal(t, w.scheduleH, w.stored(t, res.Rows[1].ID).DrugScheduleClassID())
	require.Equal(t, []completeness.Note{{Field: "drug_schedule", Code: "not_in_list", Original: "Schedule Z"}}, res.Rows[2].Notes)
	require.Equal(t, []completeness.Note{{Field: "drug_schedule", Code: "inactive", Original: "Schedule X"}}, res.Rows[3].Notes)
}

func TestImportProducts_OptionalValuesLeftEmptyWithANote(t *testing.T) {
	t.Parallel()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
	res := w.commit(t,
		productRow("1001", "INACTIVE ONE", gst("5"), func(r *command.ImportProductRow) { r.Status, r.OwnBrand = "Inactive", "yes" }),
		productRow("1002", "ODD VALUES", gst("5"), func(r *command.ImportProductRow) {
			r.Status, r.OwnBrand, r.DefaultSaleRate, r.HSNCode = "Paused", "maybe", "12.345", "30049"
		}),
		productRow("1003", "PRICED", gst("5"), func(r *command.ImportProductRow) { r.DefaultSaleRate = "123.50" }))
	require.Equal(t, []bulkimport.State{"created", "incomplete", "created"}, states(res))
	first := w.stored(t, res.Rows[0].ID)
	require.False(t, first.IsActive(), "Status Inactive is created inactive")
	require.True(t, *first.OwnBrand())
	require.ElementsMatch(t, []completeness.Note{
		{Field: "status", Code: "invalid", Original: "Paused"},
		{Field: "own_brand", Code: "invalid", Original: "maybe"},
		{Field: "default_sale_rate", Code: "invalid", Original: "12.345"},
		{Field: "hsn_code", Code: "invalid", Original: "30049"},
	}, res.Rows[1].Notes)
	require.Equal(t, []string{"hsn_code"}, fieldsOf(res.Rows[1]))
	second := w.stored(t, res.Rows[1].ID)
	require.True(t, second.IsActive())
	require.Nil(t, second.OwnBrand())
	require.Equal(t, int64(12350), w.stored(t, res.Rows[2].ID).DefaultSaleRatePaise())
}

func TestImportProducts_ContractManufacturerIsInformation(t *testing.T) {
	t.Parallel()
	medisun := command.SupplierFact{ID: uuid.NewString(), Name: "Medisun Labs", MfgLicence: "ML-1"}
	aster := command.SupplierFact{ID: uuid.NewString(), Name: "Aster Pharma"}
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional, medisun, aster)
	w.suppliers.keys["S1"] = medisun.ID
	res := w.commit(t,
		productRow("1001", "BY KEY", gst("5"), maker("old text", "S1")),
		productRow("1002", "BY NAME", gst("5"), maker("  aster PHARMA ", "")),
		productRow("1003", "UNKNOWN", gst("5"), maker("Somebody Else", "S9")))
	require.Equal(t, []bulkimport.State{"created", "created", "created"}, states(res), "nothing blocks on the manufacturer")
	require.Equal(t, "Medisun Labs", w.stored(t, res.Rows[0].ID).Manufacturer())
	require.Equal(t, "Aster Pharma", w.stored(t, res.Rows[1].ID).Manufacturer(), "an exact name takes the supplier's spelling")
	require.Equal(t, "Somebody Else", w.stored(t, res.Rows[2].ID).Manufacturer())
}

func TestImportProducts_CommitClaimsHoldsAndEmitsOneEvent(t *testing.T) {
	t.Parallel()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
	earlier := landedProduct(t, w.products, w.tid, "0999")
	res := w.commit(t,
		productRow("1001", "COMPLETE", gst("5")),
		productRow("1002", "NO RATE"),
		productRow("", "NO KEY"),
		productRow("0999", "IMPORTED BEFORE"),
		productRow("1001", "REPEATED"))
	require.Equal(t, []bulkimport.State{"created", "incomplete", "to_fix", "already_there", "to_fix"}, states(res))
	require.Equal(t, earlier.ID().String(), res.Rows[3].ID)
	require.Len(t, w.events.got, 1)
	facts := chunkFacts(t, w.events.got[0])
	require.Equal(t, []bulkimport.Claim{{SourceKey: "1001", RecordID: res.Rows[0].ID}, {SourceKey: "1002", RecordID: res.Rows[1].ID, Incomplete: true}}, facts.Claims)
	require.Equal(t, []string{"", "1001"}, heldKeys(facts))
	var payload command.ImportProductRow
	require.NoError(t, json.Unmarshal(facts.Holds[1].Payload, &payload))
	require.Equal(t, "REPEATED", payload.Name, "the inbox keeps the row as sent")
	ev, ok := w.events.got[0].(integrationevents.ProductsImportedV1)
	require.True(t, ok)
	require.Equal(t, bulkimport.KindProducts, ev.Kind)
	require.Equal(t, 2, ev.Created)
	require.Equal(t, 1, ev.Incomplete)
	require.Equal(t, 1, ev.AlreadyThere)
	require.Equal(t, 2, ev.Failed)
	require.Equal(t, w.actor.MembershipID, ev.ActorMembershipID)
	require.Len(t, ev.ProductIDs, 2)
	require.Equal(t, w.tid.String(), ev.TenantIDClaim.String())
}

func TestImportProducts_ADryRunWritesNothing(t *testing.T) {
	t.Parallel()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
	res := w.run(t, true, map[bulkimport.Kind][]string{bulkimport.KindProducts: {"1000"}},
		productRow("1001", "COMPLETE", gst("5")), productRow("1002", "NO RATE"), productRow("1000", "EARLIER CHUNK"))
	require.Equal(t, []bulkimport.State{"created", "incomplete", "to_fix"}, states(res))
	require.Empty(t, res.Rows[0].ID, "a dry run creates no record")
	require.Equal(t, []string{"gst_rate"}, fieldsOf(res.Rows[1]))
	require.Empty(t, w.products.Products)
	require.Empty(t, w.events.got)
}

func TestImportProducts_ACommitWithoutACommandIDIsRefused(t *testing.T) {
	t.Parallel()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
	_, err := w.h.Handle(t.Context(), command.ImportProductsCommand{TenantID: w.tid, Actor: w.actor,
		Request: bulkimport.LandingRequest[command.ImportProductRow]{ImportID: uuid.New(), Rows: []command.ImportProductRow{productRow("1", "X")}}})
	require.ErrorIs(t, err, bulkimport.ErrCommandIDRequired)
	require.Empty(t, w.products.Products)
}

// A product the domain refuses after the import normalised its values is a defect: the chunk fails
// whole and nothing is written, rather than a to-fix reason naming no field (review m4).
func TestImportProducts_ARecordTheDomainRefusesFailsTheChunk(t *testing.T) {
	t.Parallel()
	pol, _, _ := catalogPolicy(commercepolicy.DrugScheduleOptional)
	products, events := newFakeProductRepo(), &fakeEvents{}
	h := command.NewImportProductsHandler(&fakeUoW{}, products, pol, newFakeSuppliers(), newFakeHeldRows(), events,
		func() time.Time { return fixedNow }, func() product.ID { return "not-a-uuid" }, uuid.New)
	_, err := h.Handle(t.Context(), command.ImportProductsCommand{TenantID: newTenantID(t), Actor: bulkimport.Actor{MembershipID: uuid.New()}, CommandID: uuid.New(),
		Request: bulkimport.LandingRequest[command.ImportProductRow]{ImportID: uuid.New(), Rows: []command.ImportProductRow{productRow("1", "X")}}})
	require.ErrorIs(t, err, product.ErrInvalid)
	require.Empty(t, products.Products)
	require.Empty(t, events.got)
}

func TestImportProducts_ExactlyOneAuthor(t *testing.T) {
	t.Parallel()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
	_, err := w.h.Handle(t.Context(), command.ImportProductsCommand{TenantID: w.tid, CommandID: uuid.New(),
		Actor:   bulkimport.Actor{MembershipID: uuid.New(), OperatorPersonID: uuid.New()},
		Request: bulkimport.LandingRequest[command.ImportProductRow]{ImportID: uuid.New(), Rows: []command.ImportProductRow{productRow("1", "X")}}})
	require.ErrorIs(t, err, completeness.ErrAuthor)

	operator := uuid.New()
	w.actor = bulkimport.Actor{OperatorPersonID: operator}
	res := w.commit(t, productRow("1001", "BY STAFF", gst("5")))
	p := w.stored(t, res.Rows[0].ID)
	require.Equal(t, operator, p.OperatorPersonID())
	require.True(t, p.CreatedBy().IsZero())
	ev := w.events.got[0].(integrationevents.ProductsImportedV1)
	require.Equal(t, operator, ev.OperatorPersonID)
	require.Equal(t, uuid.Nil, ev.ActorMembershipID)
}

// A retry lands under the import that held its row (the opening stock's source reference and the
// claims name it): one naming none is refused before anything is read (Task 7 review N2).
func TestImportProducts_ARetryNamesItsImport(t *testing.T) {
	t.Parallel()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
	_, err := w.h.Handle(t.Context(), command.ImportProductsCommand{TenantID: w.tid, Actor: w.actor, Retry: &bulkimport.RetryOf{Rows: []bulkimport.RowRef{{}}},
		Request: bulkimport.LandingRequest[command.ImportProductRow]{Rows: []command.ImportProductRow{productRow("1", "X")}}})
	require.ErrorIs(t, err, bulkimport.ErrRetryWithoutImport)
	require.Empty(t, w.products.Products)
}

// A to-fix row notes each member its held copy loses (U+0000, which the inbox's hold removes) unless a
// reason or note names it already, a dry run's rows too, so a dry run answers as its commit will; the
// inbox holds the row as sent (bulkimport.HoldToFix, as every kind).
func TestImportProducts_AToFixRowNotesWhatItsHeldCopyLoses(t *testing.T) {
	t.Parallel()
	nulForm := func(r *command.ImportProductRow) { r.DosageForm = "Tab\x00let" }
	for _, dry := range []bool{true, false} {
		w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
		res := w.run(t, dry, nil, productRow("", "NO KEY", nulForm), productRow("1002", "Nul\x00Name"))
		require.Equal(t, []bulkimport.State{"to_fix", "to_fix"}, states(res), "dry run %v", dry)
		require.Equal(t, []completeness.Note{{Field: "dosage_form", Code: completeness.NoteInvalidCharacters}}, res.Rows[0].Notes, "dry run %v", dry)
		require.Empty(t, res.Rows[1].Notes, "dry run %v: the reason names the name already", dry)
		if !dry {
			facts := chunkFacts(t, w.events.got[0])
			require.Len(t, facts.Holds, 2)
			require.Equal(t, bulkimport.WaitingFor(res.Rows[0].Reasons), facts.Holds[0].WaitingFor)
		}
	}
}

// An import tolerates what create refuses: a percent no active rate of the company has lands the
// product without a rate, noted and incomplete.
func TestImportProducts_OffSlabPercentIsIncomplete(t *testing.T) {
	t.Parallel()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
	res := w.commit(t, productRow("2001", "ODDCIN", gst("13.5")))
	require.Equal(t, bulkimport.StateIncomplete, res.Rows[0].State)
	require.Contains(t, fieldsOf(res.Rows[0]), "gst_rate")
	require.Equal(t, []completeness.Note{{Field: "gst_rate", Code: "gst_rate_not_active", Original: "13.5"}}, res.Rows[0].Notes)
	_, has := w.stored(t, res.Rows[0].ID).GSTRateBps()
	require.False(t, has)
}

func TestImportProducts_AMakerKeyNotYetLandedIsKeptToLinkLater(t *testing.T) {
	t.Parallel()
	medisun := command.SupplierFact{ID: uuid.NewString(), Name: "Medisun Labs"}
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional, medisun)
	w.suppliers.keys["S1"] = medisun.ID
	res := w.commit(t,
		productRow("1001", "LANDED", gst("5"), maker("", "S1")),
		productRow("1002", "HELD", gst("5"), maker("Printed Name", " S9 ")),
		productRow("1003", "NO KEY", gst("5"), maker("Printed Name", "")))
	require.Empty(t, w.stored(t, res.Rows[0].ID).PendingMakerKey(), "a maker that landed is linked: nothing waits")
	held := w.stored(t, res.Rows[1].ID)
	require.Equal(t, "S9", held.PendingMakerKey(), "the key the row named, trimmed")
	require.Equal(t, "Printed Name", held.Manufacturer(), "the printed text stands until the supplier lands")
	require.Empty(t, w.stored(t, res.Rows[2].ID).PendingMakerKey(), "a name alone has no key to wait on")
}
