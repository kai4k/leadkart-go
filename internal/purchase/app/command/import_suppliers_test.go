package command_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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

// fakeLedger is the imports module's store as a per-row kind sees it: the keys earlier imports
// claimed, and every Land the kind ran.
type fakeLedger struct {
	known map[string]bulkimport.Known
	lands []bulkimport.Landing
	reads int
}

func (l *fakeLedger) Known(_ context.Context, _ tenancy.ID, kind bulkimport.Kind, keys []string) (map[string]bulkimport.Known, error) {
	l.reads++
	out := map[string]bulkimport.Known{}
	for _, k := range keys {
		if v, ok := l.known[k]; ok && kind == bulkimport.KindSuppliers {
			out[k] = v
		}
	}
	return out, nil
}

func (l *fakeLedger) Land(_ context.Context, _ tenancy.ID, _ uuid.UUID, _ bulkimport.Kind, _ bulkimport.Actor, in bulkimport.Landing) (int, error) {
	l.lands = append(l.lands, in)
	return len(in.Holds), nil
}

// heldKeys is the source keys the ledger was asked to hold, in order.
func (l *fakeLedger) heldKeys() []string {
	var out []string
	for _, land := range l.lands {
		for _, h := range land.Holds {
			out = append(out, h.SourceKey)
		}
	}
	return out
}

type fakeEnqueuer struct{ events []integrationevents.Event }

func (e *fakeEnqueuer) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	e.events = append(e.events, evs...)
	return nil
}

type importRig struct {
	w          *world
	h          command.ImportSuppliersHandler
	ledger     *fakeLedger
	events     *fakeEnqueuer
	existingID supplier.ID
}

func newImportRig(t *testing.T) *importRig {
	t.Helper()
	w := newWorld(t)
	r := &importRig{w: w, ledger: &fakeLedger{known: map[string]bulkimport.Known{
		"S0": {RecordID: newID(), ImportID: uuid.New()},
	}}, events: &fakeEnqueuer{}}
	r.existingID = w.manufacturer(takenGSTIN)
	r.h = command.NewImportSuppliersHandler(w.uow, w.suppliers, r.ledger, r.events, clock,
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
		supplierRow("S5", "Nowhere"),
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
	require.Equal(t, bulkimport.Reason{Code: "required", Field: "state"}, res.Rows[4].Reasons[0])
	require.Equal(t, r.ledger.known["S0"].RecordID, res.Rows[5].ID)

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
	res := commit(t, r, theSixRows())
	require.Equal(t, []string{"S3", "S5"}, r.ledger.heldKeys())
	require.Len(t, r.ledger.lands, 1, "one Land per chunk: its claims before its holds")
	require.Equal(t, map[string]string{"S1": res.Rows[0].ID, "S2": res.Rows[1].ID, "S4": res.Rows[3].ID}, r.ledger.lands[0].Claims)
	var held command.ImportSupplierRow
	require.NoError(t, json.Unmarshal(r.ledger.lands[0].Holds[0].Payload, &held))
	require.Equal(t, theSixRows()[2], held, "the inbox keeps the row as sent")
	require.Equal(t, 1, r.w.suppliers.AddManyCalls, "one statement per chunk")

	require.Len(t, r.events.events, 1)
	ev, ok := r.events.events[0].(integrationevents.SuppliersImportedV1)
	require.True(t, ok)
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
	require.Equal(t, r.ledger.known["S0"].RecordID, res.Rows[5].ID)
	require.Empty(t, r.ledger.lands)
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
	require.Zero(t, r.ledger.reads, "nothing read")
}

// A retry from the Import inbox is one step of the inbox's own transaction: without one it fails
// closed. (In one, it holds nothing and its event says Retry: the cmd/api and adapter integration
// tests run it in a real transaction.)
func TestImportSuppliers_RetryJoinsTheTransactionAndHoldsNothing(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	_, err := r.h.Handle(t.Context(), command.ImportSuppliersCommand{TenantID: r.w.tenantID,
		Actor:   bulkimport.Actor{MembershipID: uuid.MustParse(string(r.w.actor))},
		Request: bulkimport.LandingRequest[command.ImportSupplierRow]{ImportID: uuid.New(), Rows: theSixRows()}, Retry: true})
	require.ErrorIs(t, err, pg.ErrNoActiveTx)
	require.Zero(t, r.ledger.reads)
	require.Empty(t, r.events.events)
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
	require.Zero(t, r.ledger.reads)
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

// A to-fix row answers its notes too: a GSTIN dropped as invalid is why the row has no state.
func TestImportSuppliers_AToFixRowCarriesItsNotes(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	res := commit(t, r, rows(supplierRow("F1", "Lost Co", gstin("27ABCDE"))))
	require.Equal(t, []bulkimport.State{"to_fix"}, states(res))
	require.Equal(t, []bulkimport.Reason{{Code: "required", Field: "state"}}, res.Rows[0].Reasons)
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
	require.Equal(t, []bulkimport.State{"to_fix", "to_fix", "to_fix", "to_fix"}, states(res))
	require.Equal(t, []bulkimport.Reason{{Code: "invalid_characters", Field: "source_key"}}, res.Rows[0].Reasons)
	require.Equal(t, []bulkimport.Reason{{Code: "invalid_characters", Field: "name"}}, res.Rows[1].Reasons)
	require.Empty(t, res.Rows[0].Notes, "the reason names the NUL")
	require.Empty(t, res.Rows[1].Notes, "the reason names the NUL")
	require.Equal(t, []completeness.Note{{Field: "address", Code: "invalid_characters"}}, res.Rows[2].Notes, "address_1 feeds the address, noted once")
	require.Equal(t, []completeness.Note{{Field: "phone", Code: "invalid_characters"}}, res.Rows[3].Notes, "a row Triage stopped: the held copy names it")

	require.Len(t, r.ledger.lands, 1)
	holds := r.ledger.lands[0].Holds
	require.Len(t, holds, 4)
	for i, h := range holds {
		want, err := json.Marshal(sent[i])
		require.NoError(t, err)
		require.Equal(t, string(want), string(h.Payload), "the row as sent, marshalled once: the hold strips")
	}

	kinded := commit(t, r, rows(supplierRow("K1", "Kind Co", kind("Bro\x00ker"), state("27"), licences(drugLicence, ""))))
	require.Equal(t, []completeness.Note{{Field: "kind", Code: "invalid_characters"}}, kinded.Rows[0].Notes, "a note never quotes a NUL")
}

// A retry lands under the import that held its row (its claims and its log line name it): one naming
// none is refused before anything is read (Task 7 review N2).
func TestImportSuppliers_ARetryNamesItsImport(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	_, err := r.h.Handle(t.Context(), command.ImportSuppliersCommand{TenantID: r.w.tenantID,
		Actor:   bulkimport.Actor{MembershipID: uuid.MustParse(string(r.w.actor))},
		Request: bulkimport.LandingRequest[command.ImportSupplierRow]{Rows: theSixRows()}, Retry: true})
	require.ErrorIs(t, err, bulkimport.ErrRetryWithoutImport)
	require.Zero(t, r.ledger.reads)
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
