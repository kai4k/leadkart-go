package command_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount/customeraccounttest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

var (
	custTenant   = tenant.ID("01923400-0000-7000-8000-aaaaaaaa0001")
	custImport   = uuid.MustParse("01923400-0000-7000-8000-dddddddd0001")
	custActor    = uuid.MustParse("01923400-0000-7000-8000-cccccccc00a1")
	custCommand  = uuid.MustParse("01923400-0000-7000-8000-bbbbbbbb0001")
	custAt       = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	leadL1       = "01923400-0000-7000-8000-eeeeeeee0001"
	validGSTIN08 = "08ABCDE1234F1Z5"
)

// fakeCustomerLeads is CRM's leads as the import sees them: phones held, and the customers landed
// (each holds its phone from then on, so a later chunk sees it). failTimes makes AddImported answer
// ErrCustomerPhoneTaken that many times, holding the phone first (a lead written meanwhile).
type fakeCustomerLeads struct {
	held      map[string]string
	added     []command.ImportedCustomer
	failTimes int
	calls     int
}

func (f *fakeCustomerLeads) PhonesTaken(_ context.Context, _ tenant.ID, phones []string) (map[string]string, error) {
	out := map[string]string{}
	for _, p := range phones {
		if id, ok := f.held[p]; ok {
			out[p] = id
		}
	}
	return out, nil
}

func (f *fakeCustomerLeads) AddImported(_ context.Context, _ tenant.ID, _ bulkimport.Actor, _ string, leads []command.ImportedCustomer) error {
	f.calls++
	if f.failTimes > 0 {
		f.failTimes--
		for _, l := range leads {
			if l.Profile.Phone != "" {
				f.held[l.Profile.Phone] = leadL1
			}
		}
		return command.ErrCustomerPhoneTaken
	}
	for _, l := range leads {
		if l.Profile.Phone != "" {
			f.held[l.Profile.Phone] = l.LeadID
		}
	}
	f.added = append(f.added, leads...)
	return nil
}

func (f *fakeCustomerLeads) profileOf(t *testing.T, leadID string) command.CustomerProfile {
	t.Helper()
	for _, l := range f.added {
		if l.LeadID == leadID {
			return l.Profile
		}
	}
	t.Fatalf("lead %s not landed", leadID)
	return command.CustomerProfile{}
}

// fakeImportLedger is the imports module's ledger: claims in memory per kind, every Land recorded;
// landErr, when set, is what Land answers (a key another writer claimed meanwhile).
type fakeImportLedger struct {
	claimed     map[bulkimport.Kind]map[string]bulkimport.Known
	lands       []bulkimport.Landing
	knownCalled int
	landErr     error
}

func newFakeImportLedger() *fakeImportLedger {
	return &fakeImportLedger{claimed: map[bulkimport.Kind]map[string]bulkimport.Known{}}
}

// claim records key of kind as landed by an earlier import, as record id.
func (l *fakeImportLedger) claim(kind bulkimport.Kind, key, id string) {
	if l.claimed[kind] == nil {
		l.claimed[kind] = map[string]bulkimport.Known{}
	}
	l.claimed[kind][key] = bulkimport.Known{RecordID: id, ImportID: uuid.New()}
}

func (l *fakeImportLedger) Known(_ context.Context, _ tenancy.ID, kind bulkimport.Kind, keys []string) (map[string]bulkimport.Known, error) {
	l.knownCalled++
	out := map[string]bulkimport.Known{}
	for _, k := range keys {
		if got, ok := l.claimed[kind][k]; ok {
			out[k] = got
		}
	}
	return out, nil
}

func (l *fakeImportLedger) Land(_ context.Context, _ tenancy.ID, importID uuid.UUID, kind bulkimport.Kind, _ bulkimport.Actor, land bulkimport.Landing) (int, error) {
	if l.landErr != nil {
		return 0, l.landErr
	}
	if l.claimed[kind] == nil {
		l.claimed[kind] = map[string]bulkimport.Known{}
	}
	for k, id := range land.Claims {
		l.claimed[kind][k] = bulkimport.Known{RecordID: id, ImportID: importID}
	}
	l.lands = append(l.lands, land)
	return len(land.Holds), nil
}

type allowAll struct{}

func (allowAll) Allow(string) (bool, time.Duration) { return true, 0 }

type customerImport struct {
	h        command.ImportCustomerAccountsHandler
	leads    *fakeCustomerLeads
	accounts *customeraccounttest.FakeRepository
	ledger   *fakeImportLedger
	events   *fakeEnqueuer
}

func newCustomerImport(t *testing.T) *customerImport {
	t.Helper()
	ci := &customerImport{
		leads:    &fakeCustomerLeads{held: map[string]string{}},
		accounts: customeraccounttest.NewFakeRepository(),
		ledger:   newFakeImportLedger(),
		events:   &fakeEnqueuer{},
	}
	n := 0
	ci.h = command.NewImportCustomerAccountsHandler(&fakeTenantUoW{}, ci.leads, ci.accounts, ci.ledger, ci.events, allowAll{},
		func() time.Time { return custAt },
		func() string { n++; return fmt.Sprintf("01923400-0000-7000-8000-%012d", n) },
		uuid.New)
	return ci
}

func customerRow(key, name string, opts ...func(*command.ImportCustomerRow)) command.ImportCustomerRow {
	r := command.ImportCustomerRow{Key: key, Name: name}
	for _, o := range opts {
		o(&r)
	}
	return r
}

func phoneOf(s string) func(*command.ImportCustomerRow) {
	return func(r *command.ImportCustomerRow) { r.Phone = s }
}
func pincode(s string) func(*command.ImportCustomerRow) {
	return func(r *command.ImportCustomerRow) { r.Pincode = s }
}
func address(s string) func(*command.ImportCustomerRow) {
	return func(r *command.ImportCustomerRow) { r.AddressLine1 = s }
}
func state(s string) func(*command.ImportCustomerRow) {
	return func(r *command.ImportCustomerRow) { r.State = s }
}
func gstinOf(s string) func(*command.ImportCustomerRow) {
	return func(r *command.ImportCustomerRow) { r.GSTIN = s }
}
func credit(limit, terms string) func(*command.ImportCustomerRow) {
	return func(r *command.ImportCustomerRow) { r.CreditLimit, r.TermsDays = limit, terms }
}

// complete is a customer with every gap field: it lands created.
func complete(phone string) func(*command.ImportCustomerRow) {
	return func(r *command.ImportCustomerRow) {
		r.Phone, r.Pincode, r.AddressLine1, r.State = phone, "302001", "12 MI Road", "08"
	}
}

func (ci *customerImport) run(t *testing.T, dry bool, rows ...command.ImportCustomerRow) bulkimport.LandingResult {
	t.Helper()
	res, err := ci.h.Handle(t.Context(), command.ImportCustomerAccountsCommand{
		TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor}, CommandID: custCommand,
		Request: bulkimport.LandingRequest[command.ImportCustomerRow]{DryRun: dry, ImportID: custImport, FileName: "customers.xlsx", Rows: rows},
	})
	require.NoError(t, err)
	return res
}

func (ci *customerImport) commit(t *testing.T, rows ...command.ImportCustomerRow) bulkimport.LandingResult {
	t.Helper()
	return ci.run(t, false, rows...)
}

func states(res bulkimport.LandingResult) []bulkimport.State {
	out := make([]bulkimport.State, len(res.Rows))
	for i, r := range res.Rows {
		out[i] = r.State
	}
	return out
}

func TestImportCustomerAccounts_NoPhoneIsIncompleteNotRefused(t *testing.T) {
	t.Parallel()
	ci := newCustomerImport(t)
	res := ci.commit(t, customerRow("C1", "Sharma Medicals", pincode("302001"), address("12 MI Road"), state("08")))
	require.Equal(t, bulkimport.StateIncomplete, res.Rows[0].State)
	require.Equal(t, []string{"phone"}, completeness.Fields(res.Rows[0].MissingFields))
	require.Equal(t, []completeness.Action{completeness.ActionCalling}, res.Rows[0].MissingFields[0].Blocks)
	require.Len(t, ci.leads.added, 1)
}

func TestImportCustomerAccounts_PhoneOfAnotherLeadClashes(t *testing.T) {
	t.Parallel()
	ci := newCustomerImport(t)
	ci.leads.held["+919829012345"] = leadL1
	res := ci.commit(t,
		customerRow("C1", "Sharma Medicals", complete("98290 12345")),
		customerRow("C2", "Gupta Pharma", complete("98290 54321")))
	require.Equal(t, []bulkimport.State{bulkimport.StateToFix, bulkimport.StateCreated}, states(res))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "phone", RecordID: leadL1}}, res.Rows[0].Reasons)
	require.Len(t, ci.leads.added, 1)
}

// Task 3's review: a chunk holding a phone an earlier chunk of the import landed answers that row's
// own reason (the row and the record it clashes with) and lands the rest; it never fails whole.
func TestImportCustomerAccounts_APhoneAnEarlierChunkLandedFailsOnlyItsRow(t *testing.T) {
	t.Parallel()
	ci := newCustomerImport(t)
	first := ci.commit(t, customerRow("C1", "Sharma Medicals", complete("9829012345")))
	second := ci.commit(t,
		customerRow("C2", "Sharma Medicals Branch", complete("+91 98290 12345")),
		customerRow("C3", "Gupta Pharma", complete("9829054321")))
	require.Equal(t, []bulkimport.State{bulkimport.StateToFix, bulkimport.StateCreated}, states(second))
	require.Equal(t, 0, second.Rows[0].Index)
	require.Equal(t, "C2", second.Rows[0].SourceKey)
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "phone", RecordID: first.Rows[0].ID}}, second.Rows[0].Reasons)
	require.Len(t, ci.ledger.lands, 2)
	require.Equal(t, []string{"C2"}, heldKeys(ci.ledger.lands[1]))
	require.Equal(t, map[string]string{"C3": second.Rows[1].ID}, ci.ledger.lands[1].Claims)
}

func TestImportCustomerAccounts_TwoRowsOfOnePhoneLandTheFirst(t *testing.T) {
	t.Parallel()
	ci := newCustomerImport(t)
	res := ci.commit(t,
		customerRow("C1", "Sharma Medicals", complete("9829012345")),
		customerRow("C2", "Sharma Medicals Branch", complete("09829012345")))
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated, bulkimport.StateToFix}, states(res))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "phone",
		Ref: &bulkimport.Ref{Kind: bulkimport.KindCustomerAccounts, SourceKey: "C1"}, RecordID: res.Rows[0].ID}}, res.Rows[1].Reasons)
}

// The GSTIN's state wins over the State column; a cell that names another state (or none) is noted,
// quoting the cell trimmed, as every note does.
func TestImportCustomerAccounts_StateFromGSTIN(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cell  string
		notes []completeness.Note
	}{
		{"", nil},
		{"Rajasthan", nil},
		{" rj ", nil},
		{"Maharashtra", []completeness.Note{{Field: "state", Code: "invalid", Original: "Maharashtra"}}},
		{" Atlantis ", []completeness.Note{{Field: "state", Code: "invalid", Original: "Atlantis"}}},
	} {
		ci := newCustomerImport(t)
		res := ci.commit(t, customerRow("C1", "Sharma Medicals", gstinOf(validGSTIN08), state(tc.cell)))
		p := ci.leads.profileOf(t, res.Rows[0].ID)
		require.Equal(t, "08", p.StateCode, tc.cell)
		require.Equal(t, validGSTIN08, p.GSTIN, tc.cell)
		if tc.notes == nil {
			require.Empty(t, res.Rows[0].Notes, tc.cell)
			continue
		}
		require.Equal(t, tc.notes, res.Rows[0].Notes, tc.cell)
	}
}

func TestImportCustomerAccounts_StateFromTheStateColumn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ cell, code string }{{"Maharashtra", "27"}, {"27", "27"}, {"rj", "08"}, {"Orissa", "21"}} {
		ci := newCustomerImport(t)
		res := ci.commit(t, customerRow("C1", "Sharma Medicals", gstinOf("27ABCDE"), state(tc.cell)))
		require.Equal(t, tc.code, ci.leads.profileOf(t, res.Rows[0].ID).StateCode, tc.cell)
		require.Equal(t, []completeness.Note{{Field: "gstin", Code: "invalid", Original: "27ABCDE"}}, res.Rows[0].Notes, tc.cell)
	}
}

// Values Go cannot keep are left empty with a note; the customer still lands (incomplete when the
// value was a gap field).
func TestImportCustomerAccounts_InvalidValuesAreDroppedWithANote(t *testing.T) {
	t.Parallel()
	ci := newCustomerImport(t)
	res := ci.commit(t, command.ImportCustomerRow{Key: "C1", Name: "Sharma Medicals", Phone: "12345", Pincode: "02001",
		AddressLine1: "12 MI Road", State: "Atlantis", PAN: "ABCDE", Email: "not-an-email", CreditLimit: "-5", TermsDays: "400",
		BusinessType: "Retail", MedicineSystem: "Homeopathic"})
	require.Equal(t, bulkimport.StateIncomplete, res.Rows[0].State)
	require.Equal(t, []string{"phone", "pincode", "state_code"}, completeness.Fields(res.Rows[0].MissingFields))
	require.Equal(t, []completeness.Note{
		{Field: "phone", Code: "invalid", Original: "12345"},
		{Field: "pincode", Code: "invalid", Original: "02001"},
		{Field: "state", Code: "invalid", Original: "Atlantis"},
		{Field: "pan", Code: "invalid", Original: "ABCDE"},
		{Field: "email", Code: "invalid", Original: "not-an-email"},
		{Field: "business_type", Code: "invalid", Original: "Retail"},
		{Field: "medicine_system", Code: "invalid", Original: "Homeopathic"},
		{Field: "credit_limit", Code: "invalid", Original: "-5"},
		{Field: "terms_days", Code: "invalid", Original: "400"},
	}, res.Rows[0].Notes)
	// neither credit value survived: no account is written
	a, err := ci.accounts.Get(t.Context(), custTenant, res.Rows[0].ID)
	require.NoError(t, err)
	require.Zero(t, a.Version())
}

func TestImportCustomerAccounts_ProfileValuesAreNormalised(t *testing.T) {
	t.Parallel()
	ci := newCustomerImport(t)
	res := ci.commit(t, command.ImportCustomerRow{Key: "C1", Name: " Sharma Medicals ", ContactPerson: "Ravi Sharma",
		AddressLine1: "12 MI Road", AddressLine2: "Near GPO", City: "Jaipur", District: "Jaipur", Pincode: "302 001",
		State: "Rajasthan", PAN: "abcpe1234f", DrugLicenceNumbers: "20B-123, 21B-124", Phone: "+91-98290-12345",
		Email: "Ravi@Example.com", BusinessType: "Third party", MedicineSystem: "allopathic"})
	require.Equal(t, bulkimport.StateCreated, res.Rows[0].State)
	require.Equal(t, command.CustomerProfile{Name: "Sharma Medicals", ContactPerson: "Ravi Sharma", AddressLine1: "12 MI Road",
		AddressLine2: "Near GPO", City: "Jaipur", District: "Jaipur", Pincode: "302001", StateCode: "08", PAN: "ABCPE1234F",
		DrugLicenceNumbers: "20B-123, 21B-124", Phone: "+919829012345", Email: "ravi@example.com", BusinessType: "ThirdParty",
		MedicineSystem: "Allopathic"}, ci.leads.profileOf(t, res.Rows[0].ID))
}

func TestImportCustomerAccounts_ANameOverTheBoundIsToFix(t *testing.T) {
	t.Parallel()
	ci := newCustomerImport(t)
	res := ci.commit(t, customerRow("C1", strings.Repeat("a", 201)), customerRow("C2", "Gupta Pharma"))
	require.Equal(t, []bulkimport.State{bulkimport.StateToFix, bulkimport.StateIncomplete}, states(res))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeTooLong, Field: "name"}}, res.Rows[0].Reasons)
}

// An account is written only for a row that sets credit terms or a limit, as version 1.
func TestImportCustomerAccounts_AnAccountOnlyWhenTermsOrLimitAreGiven(t *testing.T) {
	t.Parallel()
	ci := newCustomerImport(t)
	res := ci.commit(t,
		customerRow("C1", "Sharma Medicals", credit("50000.50", "30")),
		customerRow("C2", "Gupta Pharma", credit("", "45")),
		customerRow("C3", "Mehta Drugs"))
	a, err := ci.accounts.Get(t.Context(), custTenant, res.Rows[0].ID)
	require.NoError(t, err)
	require.Equal(t, int64(1), a.Version())
	require.Equal(t, int64(5000050), *a.LimitPaise())
	require.Equal(t, 30, *a.TermsDays())
	b, err := ci.accounts.Get(t.Context(), custTenant, res.Rows[1].ID)
	require.NoError(t, err)
	require.Nil(t, b.LimitPaise())
	require.Equal(t, 45, *b.TermsDays())
	c, err := ci.accounts.Get(t.Context(), custTenant, res.Rows[2].ID)
	require.NoError(t, err)
	require.Zero(t, c.Version())
}

func heldKeys(l bulkimport.Landing) []string {
	out := []string{}
	for _, h := range l.Holds {
		out = append(out, h.SourceKey)
	}
	return out
}

func TestImportCustomerAccounts_CommitHoldsToFixRowsAndEmitsOneEvent(t *testing.T) {
	t.Parallel()
	ci := newCustomerImport(t)
	ci.ledger.claim(bulkimport.KindCustomerAccounts, "C0", leadL1)
	res := ci.commit(t,
		customerRow("C1", "Sharma Medicals", complete("9829012345")),
		customerRow("C2", "Gupta Pharma"),
		customerRow("C3", ""),
		customerRow("C0", "Earlier"),
		customerRow("C1", "Repeated"))
	require.Equal(t, []bulkimport.State{"created", "incomplete", "to_fix", "already_there", "to_fix"}, states(res))
	require.Equal(t, leadL1, res.Rows[3].ID)
	require.Len(t, ci.ledger.lands, 1)
	require.Equal(t, []string{"C3", "C1"}, heldKeys(ci.ledger.lands[0]))
	require.JSONEq(t, `{"source_key":"C3","name":"","contact_person":"","address_line1":"","address_line2":"","city":"",
		"district":"","pincode":"","state":"","gstin":"","pan":"","drug_licence_numbers":"","phone":"","email":"",
		"credit_limit":"","terms_days":"","business_type":"","medicine_system":""}`, string(ci.ledger.lands[0].Holds[0].Payload))
	require.Len(t, ci.events.events, 1)
	evt, ok := ci.events.events[0].(integrationevents.CustomerAccountsImportedV1)
	require.True(t, ok)
	require.Equal(t, custTenant.String(), evt.TenantID)
	require.Equal(t, bulkimport.KindCustomerAccounts, evt.Kind)
	require.Equal(t, custImport, evt.ImportID)
	require.Equal(t, custActor, evt.ActorMembershipID)
	require.Equal(t, []int{2, 1, 1, 2}, []int{evt.Created, evt.Incomplete, evt.AlreadyThere, evt.Failed})
	require.False(t, evt.Retry)
	require.Equal(t, []uuid.UUID{uuid.MustParse(res.Rows[0].ID), uuid.MustParse(res.Rows[1].ID)}, evt.LeadIDs)
}

func TestImportCustomerAccounts_ADryRunWritesNothing(t *testing.T) {
	t.Parallel()
	ci := newCustomerImport(t)
	res := ci.run(t, true, customerRow("C1", "Sharma Medicals", complete("9829012345")), customerRow("C2", "Gupta Pharma"))
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated, bulkimport.StateIncomplete}, states(res))
	require.Empty(t, res.Rows[0].ID)
	require.Zero(t, ci.leads.calls)
	require.Empty(t, ci.ledger.lands)
	require.Empty(t, ci.events.events)
}

func TestImportCustomerAccounts_ACommitWithoutACommandIDIsRefused(t *testing.T) {
	t.Parallel()
	ci := newCustomerImport(t)
	_, err := ci.h.Handle(t.Context(), command.ImportCustomerAccountsCommand{TenantID: custTenant,
		Actor:   bulkimport.Actor{MembershipID: custActor},
		Request: bulkimport.LandingRequest[command.ImportCustomerRow]{ImportID: custImport, Rows: []command.ImportCustomerRow{customerRow("C1", "Sharma")}}})
	require.ErrorIs(t, err, bulkimport.ErrCommandIDRequired)
	require.Zero(t, ci.ledger.knownCalled)
}

func TestImportCustomerAccounts_RetryRefusesWithoutATransaction(t *testing.T) {
	t.Parallel()
	ci := newCustomerImport(t)
	_, err := ci.h.Handle(t.Context(), command.ImportCustomerAccountsCommand{TenantID: custTenant,
		Actor: bulkimport.Actor{MembershipID: custActor}, Retry: true,
		Request: bulkimport.LandingRequest[command.ImportCustomerRow]{ImportID: custImport, Rows: []command.ImportCustomerRow{customerRow("C1", "Sharma")}}})
	require.ErrorIs(t, err, pg.ErrNoActiveTx)
	require.Zero(t, ci.ledger.knownCalled)
	require.Zero(t, ci.leads.calls)
}

// A lead written by another transaction between the phone check and the insert: the commit is run
// again once, and the row then answers its clash; a second race is the 409 import_conflict.
func TestImportCustomerAccounts_APhoneTakenMeanwhileIsRetriedOnce(t *testing.T) {
	t.Parallel()
	ci := newCustomerImport(t)
	ci.leads.failTimes = 1
	res := ci.commit(t, customerRow("C1", "Sharma Medicals", complete("9829012345")), customerRow("C2", "Gupta Pharma"))
	require.Equal(t, []bulkimport.State{bulkimport.StateToFix, bulkimport.StateIncomplete}, states(res))
	require.Equal(t, leadL1, res.Rows[0].Reasons[0].RecordID)
	require.Equal(t, 2, ci.leads.calls)

	ci = newCustomerImport(t)
	ci.leads.failTimes = 2
	_, err := ci.h.Handle(t.Context(), command.ImportCustomerAccountsCommand{TenantID: custTenant,
		Actor: bulkimport.Actor{MembershipID: custActor}, CommandID: custCommand,
		Request: bulkimport.LandingRequest[command.ImportCustomerRow]{ImportID: custImport,
			Rows: []command.ImportCustomerRow{customerRow("C2", "Gupta Pharma")}}})
	require.ErrorIs(t, err, bulkimport.ErrConflict)
}

// A to-fix row holding U+0000 in a member its reasons and notes do not name answers the note its held
// copy will carry (bulkimport.HeldPayload), on a dry run as on its commit; a member already named
// gets no second note.
func TestImportCustomerAccounts_AToFixRowNotesWhatItsHeldCopyLoses(t *testing.T) {
	t.Parallel()
	city := func(r *command.ImportCustomerRow) { r.City = "Jai\x00pur" }
	sent := []command.ImportCustomerRow{
		customerRow("C1", "Sharma Medicals", complete("9829012345")),
		customerRow("C1", "Repeated", city),
		customerRow("C2", "Nul\x00Co", city),
	}
	wantNotes := [][]completeness.Note{
		{{Field: "city", Code: completeness.NoteInvalidCharacters}},
		{{Field: "city", Code: completeness.NoteInvalidCharacters}},
	}
	for _, dry := range []bool{true, false} {
		ci := newCustomerImport(t)
		res := ci.run(t, dry, sent...)
		require.Equal(t, []bulkimport.State{"created", "to_fix", "to_fix"}, states(res), "dry run %v", dry)
		require.Equal(t, wantNotes[0], res.Rows[1].Notes, "dry run %v", dry)
		require.Equal(t, wantNotes[1], res.Rows[2].Notes, "dry run %v", dry)
		if !dry {
			require.Len(t, ci.ledger.lands, 1)
			require.Equal(t, []string{"C1", "C2"}, heldKeys(ci.ledger.lands[0]))
		}
	}
}

// A retry lands under the import that held its row: one naming none is refused before anything is read.
func TestImportCustomerAccounts_ARetryNamesItsImport(t *testing.T) {
	t.Parallel()
	ci := newCustomerImport(t)
	_, err := ci.h.Handle(t.Context(), command.ImportCustomerAccountsCommand{TenantID: custTenant,
		Actor: bulkimport.Actor{MembershipID: custActor}, Retry: true,
		Request: bulkimport.LandingRequest[command.ImportCustomerRow]{Rows: []command.ImportCustomerRow{customerRow("C1", "Sharma")}}})
	require.ErrorIs(t, err, bulkimport.ErrRetryWithoutImport)
	require.Zero(t, ci.ledger.knownCalled)
}

// A value holding U+0000 is refused as every kind refuses it: a name is to fix, invalid_characters; any
// other value is dropped with an invalid_characters note that never quotes it (the wire contract).
func TestImportCustomerAccounts_ANULIsInvalidCharactersNeverQuoted(t *testing.T) {
	t.Parallel()
	ci := newCustomerImport(t)
	res := ci.commit(t, customerRow("C1", "Nul\x00Co"),
		customerRow("C2", "Sharma Medicals", phoneOf("98290\x0012345"), pincode("302\x00001"),
			func(r *command.ImportCustomerRow) {
				r.GSTIN, r.PAN, r.Email, r.CreditLimit, r.TermsDays = "08ABCPE\x001234F1Z5", "AB\x00", "a\x00@b.in", "1\x000", "3\x000"
			}))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeInvalidCharacters, Field: "name"}}, res.Rows[0].Reasons)
	require.Equal(t, bulkimport.StateIncomplete, res.Rows[1].State)
	for _, n := range res.Rows[1].Notes {
		require.Equal(t, completeness.Note{Field: n.Field, Code: completeness.NoteInvalidCharacters}, n)
	}
	require.Len(t, res.Rows[1].Notes, 7)
}

// A chunk has exactly one author (bulkimporthttp.Begin, as every kind): none, or both, is refused before
// anything is read.
func TestImportCustomerAccounts_ExactlyOneAuthor(t *testing.T) {
	t.Parallel()
	for _, actor := range []bulkimport.Actor{{}, {MembershipID: custActor, OperatorPersonID: uuid.New()}} {
		ci := newCustomerImport(t)
		_, err := ci.h.Handle(t.Context(), command.ImportCustomerAccountsCommand{TenantID: custTenant, Actor: actor, CommandID: custCommand,
			Request: bulkimport.LandingRequest[command.ImportCustomerRow]{ImportID: custImport, Rows: []command.ImportCustomerRow{customerRow("C1", "Sharma")}}})
		require.ErrorIs(t, err, completeness.ErrAuthor)
		require.Zero(t, ci.ledger.knownCalled)
	}
}
