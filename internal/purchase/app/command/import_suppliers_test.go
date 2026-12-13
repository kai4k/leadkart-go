package command_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier/suppliertest"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// The values of the brief's fixtures. The brief's licences ("DL-1", "ML-1") are not drug licence
// numbers (druglicence: 8 characters at least), so the rows carry real-shaped ones; S4 holds a drug
// licence because a supplier with no Kind is a trader, and a trader needs one (Task 3, ruling c2).
const (
	validGSTIN27 = "27AAACM1234C1Z5"
	takenGSTIN   = "27AAACT1234C1Z5"
	drugLicence  = "MH-W-20B-54321"
	mfgLicence   = "ML/MH/1"
)

type fakeEnqueuer struct{ events []integrationevents.Event }

func (e *fakeEnqueuer) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	e.events = append(e.events, evs...)
	return nil
}

type importRig struct {
	w          *world
	h          command.ImportSuppliersHandler
	held       *fakeHeldRows
	events     *fakeEnqueuer
	existingID supplier.ID
	// s0ID is the supplier an earlier import landed under the key S0.
	s0ID supplier.ID
}

// fakeHeldRows is the Import inbox's held rows as the retry reads them.
type fakeHeldRows struct {
	rows map[uuid.UUID]bulkimport.HeldRowView
}

func (f *fakeHeldRows) HeldRow(_ context.Context, _ tenant.ID, id uuid.UUID) (bulkimport.HeldRowView, error) {
	if v, ok := f.rows[id]; ok {
		return v, nil
	}
	return bulkimport.HeldRowView{}, bulkimport.ErrHeldRowNotFound
}

// chunkEvent is the one SuppliersImportedV1 the run enqueued.
func (r *importRig) chunkEvent(t *testing.T) integrationevents.SuppliersImportedV1 {
	t.Helper()
	require.Len(t, r.events.events, 1)
	ev, ok := r.events.events[0].(integrationevents.SuppliersImportedV1)
	require.True(t, ok)
	return ev
}

func newImportRig(t *testing.T) *importRig {
	t.Helper()
	w := newWorld(t)
	r := &importRig{w: w, held: &fakeHeldRows{rows: map[uuid.UUID]bulkimport.HeldRowView{}}, events: &fakeEnqueuer{}}
	r.existingID = w.manufacturer(takenGSTIN)
	r.s0ID = w.importedUnderKey("S0")
	r.h = command.NewImportSuppliersHandler(w.uow, w.suppliers, r.held, r.events, clock,
		func() supplier.ID { return supplier.ID(newID()) }, uuid.New)
	return r
}

type rowOption func(*command.ImportSupplierRow)

func supplierRow(key, name string, opts ...rowOption) command.ImportSupplierRow {
	r := command.ImportSupplierRow{Key: key, Name: name}
	for _, o := range opts {
		o(&r)
	}
	return r
}

func kind(k string) rowOption  { return func(r *command.ImportSupplierRow) { r.Kind = k } }
func gstin(g string) rowOption { return func(r *command.ImportSupplierRow) { r.GSTIN = g } }
func state(s string) rowOption { return func(r *command.ImportSupplierRow) { r.State = s } }
func status(s string) rowOption {
	return func(r *command.ImportSupplierRow) { r.Status = s }
}

func licences(drug, mfg string) rowOption {
	return func(r *command.ImportSupplierRow) { r.DrugLicence, r.MfgLicence = drug, mfg }
}

func rows(rs ...command.ImportSupplierRow) []command.ImportSupplierRow { return rs }

func (r *importRig) run(t *testing.T, dryRun bool, rs []command.ImportSupplierRow) (bulkimport.LandingResult, error) {
	t.Helper()
	return r.h.Handle(t.Context(), command.ImportSuppliersCommand{TenantID: r.w.tenantID,
		Actor:     bulkimport.Actor{MembershipID: uuid.MustParse(string(r.w.actor))},
		Request:   bulkimport.LandingRequest[command.ImportSupplierRow]{DryRun: dryRun, ImportID: uuid.New(), FileName: "suppliers.xlsx", LastChunk: true, Rows: rs},
		CommandID: uuid.New()})
}

func commit(t *testing.T, r *importRig, rs []command.ImportSupplierRow) bulkimport.LandingResult {
	t.Helper()
	res, err := r.run(t, false, rs)
	require.NoError(t, err)
	return res
}

func states(res bulkimport.LandingResult) []bulkimport.State {
	out := make([]bulkimport.State, 0, len(res.Rows))
	for _, l := range res.Rows {
		out = append(out, l.State)
	}
	return out
}

func theSixRows() []command.ImportSupplierRow {
	return rows(
		supplierRow("S1", "Medisun Labs", kind("Manufacturer"), gstin(validGSTIN27), licences(drugLicence, mfgLicence)),
		supplierRow("S2", "Aster Pharma", kind("Manufacturer"), state("27")),
		supplierRow("S3", "Clash Co", gstin(takenGSTIN)),
		supplierRow("S4", "Bad GSTIN", gstin("27ABCDE"), state("Maharashtra"), licences(drugLicence, "")),
		supplierRow("S5", "Nowhere", state("Atlantis")),
		supplierRow("S0", "Earlier"))
}

func TestImportSuppliers_RowsLandInTheirStates(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	res := commit(t, r, theSixRows())
	require.Equal(t, []bulkimport.State{"created", "incomplete", "to_fix", "created", "to_fix", "already_there"}, states(res))
	require.Equal(t, []string{"drug_licence", "mfg_licence"}, completeness.Fields(res.Rows[1].MissingFields))
	require.Equal(t, []completeness.Action{completeness.ActionReceivingGoods}, res.Rows[1].MissingFields[0].Blocks)
	require.Equal(t, bulkimport.Reason{Code: "clashes_with", Field: "gstin", RecordID: r.existingID.String()}, res.Rows[2].Reasons[0])
	require.Equal(t, []completeness.Note{{Field: "gstin", Code: "invalid", Original: "27ABCDE"}}, res.Rows[3].Notes)
	require.Equal(t, []bulkimport.Reason{{Code: "invalid", Field: "state"}}, res.Rows[4].Reasons, "a State cell that names no state is wrong, not missing")
	require.Empty(t, res.Rows[4].Notes, "the reason names the cell; no note repeats it")
	require.Equal(t, r.s0ID.String(), res.Rows[5].ID)

	s4, err := r.w.suppliers.GetByID(t.Context(), r.w.tenantID, supplier.ID(res.Rows[3].ID))
	require.NoError(t, err)
	require.Equal(t, "27", s4.Details().StateCode, "the state column, Maharashtra, gives the state")
	require.Empty(t, s4.Details().GSTIN)
	s1, err := r.w.suppliers.GetByID(t.Context(), r.w.tenantID, supplier.ID(res.Rows[0].ID))
	require.NoError(t, err)
	require.Equal(t, "AAACM1234C", s1.Details().PAN, "the GSTIN carries the PAN")
	require.Equal(t, r.w.actor, s1.CreatedBy())
}

func TestImportSuppliers_CommitHoldsToFixRowsAndEmitsOneEvent(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	commit(t, r, theSixRows())
	ev := r.chunkEvent(t)
	require.Equal(t, []string{"S3", "S5"}, heldKeys(ev))
	var held command.ImportSupplierRow
	require.NoError(t, json.Unmarshal(ev.Holds[0].Payload, &held))
	require.Equal(t, theSixRows()[2], held, "the inbox keeps the row as sent")
	require.Equal(t, 1, r.w.suppliers.AddManyCalls, "one statement per chunk")

	require.Equal(t, 3, ev.Created)
	require.Equal(t, 1, ev.Incomplete)
	require.Equal(t, 1, ev.AlreadyThere)
	require.Equal(t, 2, ev.Failed)
	require.False(t, ev.Retry)
	require.Equal(t, bulkimport.KindSuppliers, ev.Kind)
	require.Len(t, ev.SupplierIDs, 3)
	require.Equal(t, uuid.MustParse(string(r.w.tenantID)), ev.TenantIDClaim)
}

func TestImportSuppliers_ADryRunReadsOnly(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	res, err := r.run(t, true, theSixRows())
	require.NoError(t, err)
	require.Equal(t, []bulkimport.State{"created", "incomplete", "to_fix", "created", "to_fix", "already_there"}, states(res))
	require.Empty(t, res.Rows[0].ID, "a dry run creates nothing, so names no record")
	require.Equal(t, r.s0ID.String(), res.Rows[5].ID)
	require.Empty(t, r.events.events)
	require.Zero(t, r.w.suppliers.AddManyCalls)
	require.Equal(t, int32(0), r.w.uow.runs.Load(), "a dry run opens no transaction")
}

func TestImportSuppliers_ACommitWithoutACommandIDIsRefused(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	_, err := r.h.Handle(t.Context(), command.ImportSuppliersCommand{TenantID: r.w.tenantID,
		Actor:   bulkimport.Actor{MembershipID: uuid.MustParse(string(r.w.actor))},
		Request: bulkimport.LandingRequest[command.ImportSupplierRow]{ImportID: uuid.New(), Rows: theSixRows()}})
	require.ErrorIs(t, err, bulkimport.ErrCommandIDRequired)
	require.Empty(t, r.events.events, "nothing written")
}

func TestImportSuppliers_NormalisesTheRow(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	row := supplierRow("N1", "Pack Co", kind("PACKING"), state("Karnataka"), status("Inactive"))
	row.Address1, row.Address2, row.City, row.Pincode = " Plot 4 ", "MIDC", "Pune", "411001"
	row.PaymentTermsDays, row.Phone = "45", "9876543210"
	odd := supplierRow("N2", "Odd Co", kind("Broker"), state("29"), status("Maybe"))
	odd.PaymentTermsDays = "4.5"
	far := supplierRow("N3", "Far Co", gstin("29AAACP1234C1Z5"), state("Maharashtra"), licences(drugLicence, ""))
	far.PaymentTermsDays = " 0400 "
	res := commit(t, r, rows(row, odd, far))
	require.Equal(t, []bulkimport.State{"created", "incomplete", "created"}, states(res))

	s, err := r.w.suppliers.GetByID(t.Context(), r.w.tenantID, supplier.ID(res.Rows[0].ID))
	require.NoError(t, err)
	d := s.Details()
	require.Equal(t, supplier.KindPacking, d.Kind)
	require.Equal(t, "Plot 4, MIDC, Pune, 411001", d.Address)
	require.Equal(t, "29", d.StateCode)
	require.Equal(t, 45, d.PaymentTermsDays)
	require.False(t, s.IsActive(), "Status Inactive lands inactive")

	require.Equal(t, []completeness.Note{
		{Field: "kind", Code: "invalid", Original: "Broker"},
		{Field: "status", Code: "invalid", Original: "Maybe"},
		{Field: "payment_terms_days", Code: "invalid", Original: "4.5"},
	}, res.Rows[1].Notes)
	o, err := r.w.suppliers.GetByID(t.Context(), r.w.tenantID, supplier.ID(res.Rows[1].ID))
	require.NoError(t, err)
	require.Equal(t, supplier.KindSupplier, o.Details().Kind, "an unknown kind is a trading supplier")
	require.True(t, o.IsActive())

	require.Equal(t, []completeness.Note{
		{Field: "state", Code: "invalid", Original: "Maharashtra"},
		{Field: "payment_terms_days", Code: "invalid", Original: " 0400 "},
	}, res.Rows[2].Notes, "the GSTIN's state wins over the column, noted; each note quotes the cell")
}

// Two rows of one chunk naming one GSTIN under two keys: the first lands, the second clashes with it.
func TestImportSuppliers_AGSTINRepeatedInTheChunkClashesWithItsFirstRow(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	res := commit(t, r, rows(
		supplierRow("G1", "First", gstin(validGSTIN27), licences(drugLicence, "")),
		supplierRow("G2", "Second", gstin(validGSTIN27), licences(drugLicence, ""))))
	require.Equal(t, []bulkimport.State{"created", "to_fix"}, states(res))
	require.Equal(t, bulkimport.Reason{Code: "clashes_with", Field: "gstin", Ref: &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: "G1"}},
		res.Rows[1].Reasons[0])
}

func TestImportSuppliers_ANameOverItsBoundIsToFix(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	long := make([]byte, supplier.MaxNameChars+1)
	for i := range long {
		long[i] = 'a'
	}
	res := commit(t, r, rows(supplierRow("L1", string(long), state("27")), supplierRow("L2", "Nul\x00Co", state("27"))))
	require.Equal(t, []bulkimport.Reason{{Code: "too_long", Field: "name"}}, res.Rows[0].Reasons)
	require.Equal(t, []bulkimport.Reason{{Code: "invalid_characters", Field: "name"}}, res.Rows[1].Reasons)
}

// A supplier entered by hand still holds the licences its kind needs: only an import may leave them
// out (the import never goes through that refusal).
func TestImportSuppliers_ASingleCreateStillNeedsLicences(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	h := command.NewCreateSupplierHandler(w.suppliers, clock, func() supplier.ID { return supplier.ID(newID()) })
	_, err := h.Handle(t.Context(), command.CreateSupplierCommand{TenantID: w.tenantID, Actor: w.actor,
		Details: supplier.Details{Name: "Aster Pharma", Kind: supplier.KindManufacturer, StateCode: "27"}})
	var refused *supplier.LicenceRequiredError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, []string{"drug_licence", "mfg_licence"}, refused.Fields)
}

func TestImportSupplierRow_IsKeyedByItsSourceKeyAndName(t *testing.T) {
	t.Parallel()
	row := supplierRow("K1", "Name")
	require.Equal(t, "K1", row.SourceKey())
	require.Equal(t, "Name", row.Label())
	b, err := json.Marshal(row)
	require.NoError(t, err)
	require.JSONEq(t, `{"source_key":"K1","name":"Name"}`, string(b))
}

// An import has exactly one author (preflight H1): a member or an operator person, never both or none.
func TestImportSuppliers_ExactlyOneAuthor(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	for _, actor := range []bulkimport.Actor{{}, {MembershipID: uuid.New(), OperatorPersonID: uuid.New()}} {
		_, err := r.h.Handle(t.Context(), command.ImportSuppliersCommand{TenantID: r.w.tenantID, Actor: actor, CommandID: uuid.New(),
			Request: bulkimport.LandingRequest[command.ImportSupplierRow]{ImportID: uuid.New(), Rows: theSixRows()}})
		require.ErrorIs(t, err, completeness.ErrAuthor)
	}
	require.Empty(t, r.events.events)
	operator := uuid.New()
	res, err := r.h.Handle(t.Context(), command.ImportSuppliersCommand{TenantID: r.w.tenantID, Actor: bulkimport.Actor{OperatorPersonID: operator},
		CommandID: uuid.New(), Request: bulkimport.LandingRequest[command.ImportSupplierRow]{ImportID: uuid.New(), Rows: theSixRows()[:1]}})
	require.NoError(t, err)
	s, err := r.w.suppliers.GetByID(t.Context(), r.w.tenantID, supplier.ID(res.Rows[0].ID))
	require.NoError(t, err)
	require.Equal(t, operator, s.OperatorPersonID())
	require.Empty(t, s.CreatedBy())
}

// The live-GSTIN index refusing the chunk's insert (a supplier took the GSTIN after the chunk read
// the live ones) is the bulk contract's conflict: the client dry runs the chunk again.
func TestImportSuppliers_AGSTINTakenUnderTheCommitIsAConflict(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	r.w.suppliers.AddErr = supplier.ErrGSTINTaken
	_, err := r.run(t, false, rows(supplierRow("C1", "Late Co", gstin(validGSTIN27), licences(drugLicence, ""))))
	require.ErrorIs(t, err, bulkimport.ErrConflict)
	require.Empty(t, r.events.events)
}

// The live-GSTIN rule is about live suppliers (the index is WHERE is_active): an inactive row never
// clashes on its GSTIN, and never blocks a later row of the chunk.
func TestImportSuppliers_AnInactiveRowNeverClashesOnItsGSTIN(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	res := commit(t, r, rows(
		supplierRow("I1", "Old Branch", gstin(takenGSTIN), status("Inactive"), licences(drugLicence, "")),
		supplierRow("I2", "Closed Co", gstin(validGSTIN27), status("Inactive"), licences(drugLicence, "")),
		supplierRow("I3", "Open Co", gstin(validGSTIN27), licences(drugLicence, ""))))
	require.Equal(t, []bulkimport.State{"created", "created", "created"}, states(res))
	for i := range res.Rows {
		require.Empty(t, res.Rows[i].Reasons)
	}
}

// A row left without a state (no State cell, and a GSTIN dropped as invalid) lands incomplete with its
// notes: the state is a gap that blocks purchasing (owner 2026-12-14), never a reason to hold the row.
func TestImportSuppliers_ARowWithoutAStateLandsIncompleteWithItsNotes(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	res := commit(t, r, rows(supplierRow("F1", "Lost Co", gstin("27ABCDE")), supplierRow("F2", "Quiet Co", kind("Packing"))))
	require.Equal(t, []bulkimport.State{"incomplete", "incomplete"}, states(res))
	require.Empty(t, res.Rows[0].Reasons)
	require.Equal(t, []completeness.Note{{Field: "gstin", Code: "invalid", Original: "27ABCDE"}}, res.Rows[0].Notes)
	require.Equal(t, []string{"state", "drug_licence"}, completeness.Fields(res.Rows[0].MissingFields))
	require.Equal(t, []completeness.Gap{{Field: "state", Blocks: []completeness.Action{completeness.ActionPurchasing}}}, res.Rows[1].MissingFields)
	made, err := r.w.suppliers.GetByID(t.Context(), r.w.tenantID, supplier.ID(res.Rows[1].ID))
	require.NoError(t, err)
	require.Empty(t, made.Details().StateCode)

	dry, err := r.run(t, true, rows(supplierRow("F3", "Lost Too", gstin("27ABCDE"))))
	require.NoError(t, err)
	require.Equal(t, []bulkimport.State{"incomplete"}, states(dry), "a dry run answers as the commit")
	require.Equal(t, res.Rows[0].MissingFields, dry.Rows[0].MissingFields)
}

// A to-fix row answers its notes too: a GSTIN dropped as invalid leaves the wrong State cell to settle.
func TestImportSuppliers_AToFixRowCarriesItsNotes(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	res := commit(t, r, rows(supplierRow("F1", "Lost Co", gstin("27ABCDE"), state("Atlantis"))))
	require.Equal(t, []bulkimport.State{"to_fix"}, states(res))
	require.Equal(t, []bulkimport.Reason{{Code: "invalid", Field: "state"}}, res.Rows[0].Reasons)
	require.Equal(t, []completeness.Note{{Field: "gstin", Code: "invalid", Original: "27ABCDE"}}, res.Rows[0].Notes)
}

// A row holding U+0000 is to fix and held, never a failed chunk: a key holding one is the key's own
// problem, a name holding one the name's. The held copy is the row as sent (the inbox's hold removes
// each NUL), and every lost NUL is named once: by its reason or note, else by a held-copy note.
func TestImportSuppliers_ARowHoldingNULIsHeld(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	addressed := supplierRow("A1", "Addr Co", licences(drugLicence, ""))
	addressed.Address1 = "Plot\x004"
	unnamed := supplierRow("U1", "")
	unnamed.Phone = "98\x0001"
	sent := rows(
		supplierRow("S\x001", "Key Co", state("27"), licences(drugLicence, "")),
		supplierRow("N1", "Nul\x00Co", state("27"), licences(drugLicence, "")),
		addressed, unnamed)
	res := commit(t, r, sent)
	require.Equal(t, []bulkimport.State{"to_fix", "to_fix", "incomplete", "to_fix"}, states(res), "a NUL in the address drops it, noted; the row lands")
	require.Equal(t, []bulkimport.Reason{{Code: "invalid_characters", Field: "source_key"}}, res.Rows[0].Reasons)
	require.Equal(t, []bulkimport.Reason{{Code: "invalid_characters", Field: "name"}}, res.Rows[1].Reasons)
	require.Empty(t, res.Rows[0].Notes, "the reason names the NUL")
	require.Empty(t, res.Rows[1].Notes, "the reason names the NUL")
	require.Equal(t, []completeness.Note{{Field: "address", Code: "invalid_characters"}}, res.Rows[2].Notes, "address_1 feeds the address, noted once")
	require.Equal(t, []completeness.Note{{Field: "phone", Code: "invalid_characters"}}, res.Rows[3].Notes, "a row Triage stopped: the held copy names it")

	holds := r.chunkEvent(t).Holds
	require.Len(t, holds, 3)
	for i, h := range holds {
		want, err := json.Marshal(sent[[]int{0, 1, 3}[i]])
		require.NoError(t, err)
		require.Equal(t, string(want), string(h.Payload), "the row as sent, marshalled once: the hold strips")
	}

	kinded := commit(t, r, rows(supplierRow("K1", "Kind Co", kind("Bro\x00ker"), state("27"), licences(drugLicence, ""))))
	require.Equal(t, []completeness.Note{{Field: "kind", Code: "invalid_characters"}}, kinded.Rows[0].Notes, "a note never quotes a NUL")
}

// addSpy counts the suppliers that reached the store: a clash the handler refuses by the domain rule never does.
type addSpy struct {
	*suppliertest.FakeRepository
	adds int
}

func (s *addSpy) Add(ctx context.Context, sup *supplier.Supplier) error {
	s.adds++
	return s.FakeRepository.Add(ctx, sup)
}

// The live-GSTIN rule is the domain's (supplier.GSTINClashes), asked before the insert: the index is only
// the backstop for a race.
func TestCreateSupplier_ClashIsTheDomainRule(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.manufacturer(takenGSTIN)
	spy := &addSpy{FakeRepository: w.suppliers}
	h := command.NewCreateSupplierHandler(spy, clock, func() supplier.ID { return supplier.ID(newID()) })
	_, err := h.Handle(t.Context(), command.CreateSupplierCommand{TenantID: w.tenantID, Actor: w.actor,
		Details: supplier.Details{Name: "Twin", Kind: supplier.KindPacking, GSTIN: takenGSTIN}})
	require.ErrorIs(t, err, supplier.ErrGSTINTaken)
	require.Zero(t, spy.adds, "refused before the insert")

	_, err = h.Handle(t.Context(), command.CreateSupplierCommand{TenantID: w.tenantID, Actor: w.actor,
		Details: supplier.Details{Name: "Fresh", Kind: supplier.KindPacking, GSTIN: validGSTIN27}})
	require.NoError(t, err)
	require.Equal(t, 1, spy.adds)
}

// Reactivating a supplier whose GSTIN another live supplier took meanwhile is the same rule.
func TestChangeSupplier_ReactivateIsRefusedOnATakenGSTIN(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	old := w.manufacturer(takenGSTIN)
	h := command.NewChangeSupplierHandler(w.suppliers, clock)
	_, err := h.Handle(t.Context(), command.ChangeSupplierCommand{TenantID: w.tenantID, SupplierID: old, Change: command.SupplierDeactivate})
	require.NoError(t, err)
	w.manufacturer(takenGSTIN)
	_, err = h.Handle(t.Context(), command.ChangeSupplierCommand{TenantID: w.tenantID, SupplierID: old, Change: command.SupplierReactivate})
	require.ErrorIs(t, err, supplier.ErrGSTINTaken)
}

// The import judges its rows by the domain's rule: its to-fix reasons are the rule's clashes.
func TestImportSuppliers_ClashesWithComeFromTheDomain(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	res := commit(t, r, rows(
		supplierRow("G1", "Live clash", gstin(takenGSTIN), licences(drugLicence, "")),
		supplierRow("G2", "First", gstin(validGSTIN27), licences(drugLicence, "")),
		supplierRow("G3", "Second", gstin(validGSTIN27), licences(drugLicence, ""))))
	want := supplier.GSTINClashes([]supplier.Draft{
		{Key: "G1", GSTIN: takenGSTIN, Active: true}, {Key: "G2", GSTIN: validGSTIN27, Active: true}, {Key: "G3", GSTIN: validGSTIN27, Active: true},
	}, map[string]supplier.ID{takenGSTIN: r.existingID})
	require.Len(t, want, 2)
	require.Equal(t, bulkimport.Reason{Code: "clashes_with", Field: "gstin", RecordID: want[0].Live.String()}, res.Rows[0].Reasons[0])
	require.Equal(t, bulkimport.Reason{Code: "clashes_with", Field: "gstin",
		Ref: &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: want[2].FirstKey}}, res.Rows[2].Reasons[0])
	require.Equal(t, bulkimport.State("created"), res.Rows[1].State)
}

// heldKeys is the source keys the chunk event asks the inbox to hold, in order.
func heldKeys(ev integrationevents.SuppliersImportedV1) []string {
	var out []string
	for _, h := range ev.Holds {
		out = append(out, h.SourceKey)
	}
	return out
}

// Rule 3 reads the suppliers' own keys: a key a supplier carries is already there, with that supplier.
func TestImportSuppliers_AlreadyThereFromTheRecordsOwnKey(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	res := commit(t, r, rows(supplierRow("S0", "Again"), supplierRow("S9", "New Co", state("27"), licences(drugLicence, ""))))
	require.Equal(t, []bulkimport.State{"already_there", "created"}, states(res))
	require.Equal(t, r.s0ID.String(), res.Rows[0].ID)
	require.Equal(t, 1, r.w.suppliers.AddManyCalls)
	// the supplier it made carries its key and the import that landed it
	made, err := r.w.suppliers.GetByID(t.Context(), r.w.tenantID, supplier.ID(res.Rows[1].ID))
	require.NoError(t, err)
	require.Equal(t, "S9", made.Origin().SourceKey)
	require.Equal(t, res.ImportID, made.Origin().ImportID)
}

// The to-fix rows travel on the chunk event, as the inbox keeps them: the row as sent, its reasons.
func TestImportSuppliers_HoldsTravelOnTheChunkEvent(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	commit(t, r, theSixRows())
	ev := r.chunkEvent(t)
	require.Equal(t, []string{"S3", "S5"}, heldKeys(ev))
	require.Equal(t, 2, ev.Failed)
	require.Equal(t, "clashes_with", ev.Holds[0].Reasons[0].Code)
	require.Equal(t, "invalid", ev.Holds[1].Reasons[0].Code)
	require.Nil(t, ev.Holds[0].WaitingFor)
	require.False(t, ev.Retry)
	require.Empty(t, ev.Retried)
}

// A created or incomplete row claims its key with its record, and says whether it landed incomplete.
func TestImportSuppliers_ClaimsTravelOnTheChunkEvent(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	res := commit(t, r, theSixRows())
	require.Equal(t, []bulkimport.Claim{
		{SourceKey: "S1", RecordID: res.Rows[0].ID},
		{SourceKey: "S2", RecordID: res.Rows[1].ID, Incomplete: true},
		{SourceKey: "S4", RecordID: res.Rows[3].ID},
	}, r.chunkEvent(t).Claims)
}

// holdRow puts a row in the fake inbox, open at version 3, held by import imp.
func (r *importRig) holdRow(imp uuid.UUID, row command.ImportSupplierRow) bulkimport.RowRef {
	payload, err := json.Marshal(row)
	if err != nil {
		panic(err)
	}
	id := uuid.New()
	r.held.rows[id] = bulkimport.HeldRowView{RowID: id, ImportID: imp, Kind: bulkimport.KindSuppliers, SourceKey: row.Key,
		Payload: payload, Version: 3, Open: true}
	return bulkimport.RowRef{RowID: id, Version: 3}
}

func (r *importRig) retry(t *testing.T, refs ...bulkimport.RowRef) (bulkimport.LandingResult, error) {
	t.Helper()
	return r.h.Handle(t.Context(), command.ImportSuppliersCommand{TenantID: r.w.tenantID,
		Actor: bulkimport.Actor{MembershipID: uuid.MustParse(string(r.w.actor))}, CommandID: uuid.New(),
		Retry: &bulkimport.RetryOf{Rows: refs, CascadeKinds: []bulkimport.Kind{bulkimport.KindProducts}}})
}

// A retry lands the held rows under the import that held them, in the handler's own transaction, and its
// event names the retried rows and the kinds the cascade may release; it holds nothing.
func TestImportSuppliers_RetryLandsUnderTheHeldImport(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	imp := uuid.New()
	fixed := r.holdRow(imp, supplierRow("R1", "Fixed Co", state("27"), licences(drugLicence, "")))
	still := r.holdRow(imp, supplierRow("R2", "Still Nowhere", state("Atlantis")))
	there := r.holdRow(imp, supplierRow("S0", "Landed Meanwhile"))

	res, err := r.retry(t, fixed, still, there)
	require.NoError(t, err)
	require.Equal(t, imp, res.ImportID)
	require.Equal(t, []bulkimport.State{"created", "to_fix", "already_there"}, states(res))
	made, err := r.w.suppliers.GetByID(t.Context(), r.w.tenantID, supplier.ID(res.Rows[0].ID))
	require.NoError(t, err)
	require.Equal(t, bulkimport.Origin{ImportID: imp, SourceKey: "R1"}, *made.Origin(), "landed under the held row's import")

	ev := r.chunkEvent(t)
	require.True(t, ev.Retry)
	require.Equal(t, imp, ev.ImportID)
	require.Equal(t, 1, ev.Created)
	require.Equal(t, 1, ev.AlreadyThere)
	require.Zero(t, ev.Failed, "a retry holds nothing: its rows are in the inbox already")
	require.Empty(t, ev.Holds)
	require.Equal(t, []bulkimport.Kind{bulkimport.KindProducts}, ev.CascadeKinds)
	require.Equal(t, []bulkimport.Claim{{SourceKey: "R1", RecordID: res.Rows[0].ID}}, ev.Claims)
	require.Len(t, ev.Retried, 3)
	require.Equal(t, bulkimport.RetriedRow{RowID: still.RowID, Version: 3, State: "to_fix", Reasons: res.Rows[1].Reasons}, ev.Retried[1])
	require.Equal(t, bulkimport.State("already_there"), ev.Retried[2].State)
}

// A row that is missing, closed, of another version, of another kind or no row of the kind is refused
// before anything is written.
func TestImportSuppliers_RetryRefusesAClosedOrMovedRow(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	imp := uuid.New()
	ok := r.holdRow(imp, supplierRow("R1", "Fixed Co", state("27")))
	closed := r.holdRow(imp, supplierRow("R2", "Closed Co", state("27")))
	v := r.held.rows[closed.RowID]
	v.Open = false
	r.held.rows[closed.RowID] = v
	other := r.holdRow(imp, supplierRow("R3", "Product Row"))
	v = r.held.rows[other.RowID]
	v.Kind = bulkimport.KindProducts
	r.held.rows[other.RowID] = v
	elsewhere := r.holdRow(uuid.New(), supplierRow("R4", "Other Import", state("27")))
	bad := r.holdRow(imp, supplierRow("R5", "Bad"))
	v = r.held.rows[bad.RowID]
	v.Payload = []byte(`{"source_key":"R5","name":"Bad","colour":"red"}`)
	r.held.rows[bad.RowID] = v

	for name, tc := range map[string]struct {
		refs []bulkimport.RowRef
		want error
	}{
		"missing":      {[]bulkimport.RowRef{{RowID: uuid.New(), Version: 3}}, bulkimport.ErrHeldRowNotFound},
		"closed":       {[]bulkimport.RowRef{ok, closed}, bulkimport.ErrHeldRowClosed},
		"moved":        {[]bulkimport.RowRef{{RowID: ok.RowID, Version: 2}}, bulkimport.ErrHeldRowMoved},
		"another kind": {[]bulkimport.RowRef{other}, bulkimport.ErrHeldRowNotFound},
		"two imports":  {[]bulkimport.RowRef{ok, elsewhere}, bulkimport.ErrHeldRowNotFound},
		"not a row":    {[]bulkimport.RowRef{bad}, bulkimport.ErrHeldPayloadInvalid},
		"none":         {nil, bulkimport.ErrHeldRowNotFound},
	} {
		_, err := r.retry(t, tc.refs...)
		require.ErrorIs(t, err, tc.want, name)
	}
	require.Empty(t, r.events.events)
	require.Zero(t, r.w.suppliers.AddManyCalls)
}

// Two commits of one key racing: the second one's insert is refused by the key's unique index, which the
// bulk contract answers as its conflict, nothing written.
func TestImportSuppliers_TakenKeyIsImportConflict(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	r.w.suppliers.AddErr = supplier.ErrSourceKeyTaken
	_, err := r.run(t, false, rows(supplierRow("C1", "Late Co", state("27"), licences(drugLicence, ""))))
	require.ErrorIs(t, err, bulkimport.ErrConflict)
	require.Empty(t, r.events.events)
}

// A key an earlier chunk of the SAME import landed is a repeat inside the workbook (ADR 0081 rule 2): the
// second row is held as duplicate_in_workbook, not skipped as already there with the first row's record.
func TestImportSuppliers_AKeyAnEarlierChunkOfTheImportLandedIsADuplicate(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	imp := uuid.New()
	land := func(rs ...command.ImportSupplierRow) bulkimport.LandingResult {
		res, err := r.h.Handle(t.Context(), command.ImportSuppliersCommand{TenantID: r.w.tenantID,
			Actor:     bulkimport.Actor{MembershipID: uuid.MustParse(string(r.w.actor))},
			Request:   bulkimport.LandingRequest[command.ImportSupplierRow]{ImportID: imp, FileName: "suppliers.xlsx", Rows: rs},
			CommandID: uuid.New()})
		require.NoError(t, err)
		return res
	}
	require.Equal(t, []bulkimport.State{"created"}, states(land(supplierRow("D1", "First", gstin(validGSTIN27), licences(drugLicence, "")))))
	second := land(supplierRow("D1", "Second", state("27"), licences(drugLicence, "")))
	require.Equal(t, []bulkimport.State{"to_fix"}, states(second))
	require.Equal(t, bulkimport.CodeDuplicateInWorkbook, second.Rows[0].Reasons[0].Code)
}
