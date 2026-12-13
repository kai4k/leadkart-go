package command_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount/customeraccounttest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

var (
	custTenant  = tenant.ID("01923400-0000-7000-8000-aaaaaaaa0001")
	custImport  = uuid.MustParse("01923400-0000-7000-8000-dddddddd0001")
	custActor   = uuid.MustParse("01923400-0000-7000-8000-cccccccc00a1")
	custCommand = uuid.MustParse("01923400-0000-7000-8000-bbbbbbbb0001")
	custAt      = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	leadL1      = "01923400-0000-7000-8000-eeeeeeee0001"
	leadL2      = "01923400-0000-7000-8000-eeeeeeee0002"
)

type accountImport struct {
	h         command.ImportCustomerAccountsHandler
	customers fakeCustomerKeys
	accounts  *customeraccounttest.FakeRepository
	held      fakeHeldRows
	events    *fakeEnqueuer
}

func newAccountImport(t *testing.T) *accountImport {
	t.Helper()
	ai := &accountImport{
		customers: fakeCustomerKeys{"C1": leadL1, "C2": leadL2},
		accounts:  customeraccounttest.NewFakeRepository(),
		held:      fakeHeldRows{},
		events:    &fakeEnqueuer{},
	}
	ai.h = command.NewImportCustomerAccountsHandler(&fakeTenantUoW{}, ai.customers, ai.accounts, ai.held, ai.events,
		func() time.Time { return custAt }, uuid.New)
	return ai
}

func accountRow(key, limit, terms string) command.ImportCustomerAccountRow {
	return command.ImportCustomerAccountRow{Key: key, CreditLimit: limit, TermsDays: terms}
}

func (ai *accountImport) run(t *testing.T, dry bool, rows ...command.ImportCustomerAccountRow) bulkimport.LandingResult {
	t.Helper()
	res, err := ai.h.Handle(t.Context(), command.ImportCustomerAccountsCommand{
		TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor}, CommandID: custCommand,
		Request: bulkimport.LandingRequest[command.ImportCustomerAccountRow]{DryRun: dry, ImportID: custImport, FileName: "customers.xlsx", Rows: rows},
	})
	require.NoError(t, err)
	return res
}

func states(res bulkimport.LandingResult) []bulkimport.State {
	out := make([]bulkimport.State, len(res.Rows))
	for i, r := range res.Rows {
		out[i] = r.State
	}
	return out
}

// A row lands as its customer's credit account, carrying the row's key, and claims it on the event.
func TestImportCustomerAccounts_LandsTheAccountOnTheCustomersKey(t *testing.T) {
	t.Parallel()
	ai := newAccountImport(t)
	res := ai.run(t, false, accountRow("C1", "50000", "45"), accountRow("C2", "", ""))
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated, bulkimport.StateCreated}, states(res))
	require.Equal(t, leadL1, res.Rows[0].ID)

	a, err := ai.accounts.GetByID(t.Context(), custTenant, leadL1)
	require.NoError(t, err)
	require.EqualValues(t, 1, a.Version())
	require.Equal(t, 45, *a.TermsDays())
	require.Equal(t, int64(5000000), *a.LimitPaise())
	require.Equal(t, "C1", a.Origin().SourceKey)
	require.Equal(t, custImport, a.Origin().ImportID)

	evt, ok := chunkEvent[integrationevents.CustomerAccountsImportedV1](ai.events.events)
	require.True(t, ok)
	require.Equal(t, []bulkimport.Claim{{SourceKey: "C1", RecordID: leadL1}, {SourceKey: "C2", RecordID: leadL2}}, evt.Claims)
	require.Empty(t, evt.Holds)
	require.Len(t, ai.accounts.Registered(), 2)
}

// A customer that has not landed leaves the row to fix, waiting for it, and the row is held on the event.
func TestImportCustomerAccounts_WaitsForItsCustomer(t *testing.T) {
	t.Parallel()
	ai := newAccountImport(t)
	res := ai.run(t, false, accountRow("C1", "100", ""), accountRow("C9", "100", ""))
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated, bulkimport.StateToFix}, states(res))
	ref := &bulkimport.Ref{Kind: bulkimport.KindCustomers, SourceKey: "C9"}
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeWaitingFor, Ref: ref}}, res.Rows[1].Reasons)

	evt, _ := chunkEvent[integrationevents.CustomerAccountsImportedV1](ai.events.events)
	require.Len(t, evt.Holds, 1)
	require.Equal(t, "C9", evt.Holds[0].SourceKey)
	require.Equal(t, ref, evt.Holds[0].WaitingFor)
	require.Equal(t, 1, evt.Failed)

	// A dry run assumes the customers of earlier sheets.
	dry, err := ai.h.Handle(t.Context(), command.ImportCustomerAccountsCommand{TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor},
		Request: bulkimport.LandingRequest[command.ImportCustomerAccountRow]{DryRun: true, ImportID: custImport, FileName: "f.xlsx",
			AssumeKeys: map[bulkimport.Kind][]string{bulkimport.KindCustomers: {"C9"}}, Rows: []command.ImportCustomerAccountRow{accountRow("C9", "100", "")}}})
	require.NoError(t, err)
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated}, states(dry))
	require.Empty(t, dry.Rows[0].ID, "a dry run lands nothing")
}

// The row is the credit columns only: a profile member is refused by the strict decode.
func TestImportCustomerAccounts_RefusesAProfileMember(t *testing.T) {
	t.Parallel()
	for _, member := range []string{"name", "phone", "gstin", "address_line1", "contact_person", "state"} {
		body := fmt.Sprintf(`{"dry_run":true,"file_name":"f.xlsx","rows":[{"source_key":"C1","%s":"x"}]}`, member)
		_, ok := decodeLanding[command.ImportCustomerAccountRow](t, body)
		require.False(t, ok, member)
	}
	_, ok := decodeLanding[command.ImportCustomerAccountRow](t, `{"dry_run":true,"file_name":"f.xlsx","rows":[{"source_key":"C1","credit_limit":"1","terms_days":"30"}]}`)
	require.True(t, ok)
}

// A key an earlier import put on an account is already there with that account, from the record
// itself; a key this import landed in an earlier chunk is a repeat in the workbook.
func TestImportCustomerAccounts_AlreadyThereFromTheRecordsOwnKey(t *testing.T) {
	t.Parallel()
	ai := newAccountImport(t)
	first := ai.run(t, false, accountRow("C1", "100", ""))
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated}, states(first))

	// the same import's later chunk repeating the key: the first row won
	repeat := ai.run(t, false, accountRow("C1", "200", ""))
	require.Equal(t, []bulkimport.State{bulkimport.StateToFix}, states(repeat))
	require.Equal(t, bulkimport.CodeDuplicateInWorkbook, repeat.Rows[0].Reasons[0].Code)

	// a re-run (a new import) finds the key on the account
	res, err := ai.h.Handle(t.Context(), command.ImportCustomerAccountsCommand{
		TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor}, CommandID: custCommand,
		Request: bulkimport.LandingRequest[command.ImportCustomerAccountRow]{ImportID: uuid.New(), FileName: "again.xlsx", Rows: []command.ImportCustomerAccountRow{accountRow("C1", "100", "")}},
	})
	require.NoError(t, err)
	require.Equal(t, []bulkimport.State{bulkimport.StateAlreadyThere}, states(res))
	require.Equal(t, leadL1, res.Rows[0].ID)
	require.Len(t, ai.accounts.Registered(), 1, "an already-there row registers nothing")
}

// A value that cannot be kept is left to the company default, with a note; the row still lands.
func TestImportCustomerAccounts_BadValuesAreNotedNotRefused(t *testing.T) {
	t.Parallel()
	ai := newAccountImport(t)
	res := ai.run(t, false, accountRow("C1", "-5", "366"))
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated}, states(res))
	require.Len(t, res.Rows[0].Notes, 2)
	a, err := ai.accounts.GetByID(t.Context(), custTenant, leadL1)
	require.NoError(t, err)
	require.Nil(t, a.TermsDays())
	require.Nil(t, a.LimitPaise())
}

// A key landed by another commit meanwhile is the import's conflict, and nothing is written.
func TestImportCustomerAccounts_TakenKeyIsImportConflict(t *testing.T) {
	t.Parallel()
	ai := newAccountImport(t)
	raced := command.NewImportCustomerAccountsHandler(&fakeTenantUoW{}, ai.customers, racingAccounts{ai.accounts}, ai.held, ai.events,
		func() time.Time { return custAt }, uuid.New)
	_, err := raced.Handle(t.Context(), command.ImportCustomerAccountsCommand{
		TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor}, CommandID: custCommand,
		Request: bulkimport.LandingRequest[command.ImportCustomerAccountRow]{ImportID: custImport, FileName: "f.xlsx", Rows: []command.ImportCustomerAccountRow{accountRow("C1", "1", "")}},
	})
	require.ErrorIs(t, err, bulkimport.ErrConflict)
	require.Empty(t, ai.events.events)
}

// racingAccounts judges a chunk as free of keys, then refuses the write: another commit took the key.
type racingAccounts struct {
	*customeraccounttest.FakeRepository
}

func (racingAccounts) ListIDsBySourceKeys(context.Context, tenant.ID, []string) (map[string]bulkimport.Known, error) {
	return map[string]bulkimport.Known{}, nil
}

func (racingAccounts) AddMany(context.Context, tenant.ID, []*customeraccount.Account) error {
	return customeraccount.ErrSourceKeyTaken
}

func TestImportCustomerAccounts_CommitNeedsACommandID(t *testing.T) {
	t.Parallel()
	ai := newAccountImport(t)
	_, err := ai.h.Handle(t.Context(), command.ImportCustomerAccountsCommand{
		TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor},
		Request: bulkimport.LandingRequest[command.ImportCustomerAccountRow]{ImportID: custImport, FileName: "f.xlsx", Rows: []command.ImportCustomerAccountRow{accountRow("C1", "1", "")}},
	})
	require.ErrorIs(t, err, bulkimport.ErrCommandIDRequired)
}

// A retry lands the held row under the import that held it, and its chunk event says how it landed.
func TestImportCustomerAccounts_RetryLandsUnderTheHeldImport(t *testing.T) {
	t.Parallel()
	ai := newAccountImport(t)
	heldImport := uuid.New()
	row := held(t, bulkimport.KindCustomerAccounts, heldImport, "C1", 3, accountRow("C1", "100", "30"))
	ai.held[row.RowID] = row
	chunk := uuid.New()

	res, err := ai.h.Handle(t.Context(), command.ImportCustomerAccountsCommand{
		TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor}, ChunkID: chunk,
		Retry: &bulkimport.RetryOf{Rows: []bulkimport.RowRef{{RowID: row.RowID, Version: 3}}, CascadeKinds: []bulkimport.Kind{bulkimport.KindOpeningReceivables}},
	})
	require.NoError(t, err)
	require.Equal(t, heldImport, res.ImportID)
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated}, states(res))

	evt, ok := chunkEvent[integrationevents.CustomerAccountsImportedV1](ai.events.events)
	require.True(t, ok)
	require.True(t, evt.Retry)
	require.Equal(t, chunk, evt.ChunkID)
	require.Equal(t, heldImport, evt.ImportID)
	require.Equal(t, []bulkimport.Kind{bulkimport.KindOpeningReceivables}, evt.CascadeKinds)
	require.Equal(t, []bulkimport.RetriedRow{{RowID: row.RowID, Version: 3, State: bulkimport.StateCreated}}, evt.Retried)
	require.Equal(t, heldImport, mustAccount(t, ai, leadL1).Origin().ImportID)
}

// A row that is gone, of another kind, closed or edited since is refused, and nothing lands.
func TestImportCustomerAccounts_RetryRefusesAClosedOrMovedRow(t *testing.T) {
	t.Parallel()
	ai := newAccountImport(t)
	open := held(t, bulkimport.KindCustomerAccounts, uuid.New(), "C1", 2, accountRow("C1", "1", ""))
	closed := open
	closed.RowID, closed.Open = uuid.New(), false
	other := held(t, bulkimport.KindOpeningReceivables, uuid.New(), "C1", 2, accountRow("C1", "1", ""))
	for _, r := range []bulkimport.HeldRowView{open, closed, other} {
		ai.held[r.RowID] = r
	}
	for name, tc := range map[string]struct {
		ref  bulkimport.RowRef
		want error
	}{
		"missing":         {bulkimport.RowRef{RowID: uuid.New(), Version: 1}, bulkimport.ErrHeldRowNotFound},
		"another kind":    {bulkimport.RowRef{RowID: other.RowID, Version: 2}, bulkimport.ErrHeldRowNotFound},
		"closed":          {bulkimport.RowRef{RowID: closed.RowID, Version: 2}, bulkimport.ErrHeldRowClosed},
		"edited since":    {bulkimport.RowRef{RowID: open.RowID, Version: 1}, bulkimport.ErrHeldRowMoved},
		"payload invalid": {},
	} {
		if name == "payload invalid" {
			bad := held(t, bulkimport.KindCustomerAccounts, uuid.New(), "C1", 1, map[string]string{"source_key": "C1", "phone": "1"})
			ai.held[bad.RowID] = bad
			tc = struct {
				ref  bulkimport.RowRef
				want error
			}{bulkimport.RowRef{RowID: bad.RowID, Version: 1}, bulkimport.ErrHeldPayloadInvalid}
		}
		_, err := ai.h.Handle(t.Context(), command.ImportCustomerAccountsCommand{
			TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor},
			Retry: &bulkimport.RetryOf{Rows: []bulkimport.RowRef{tc.ref}},
		})
		require.ErrorIs(t, err, tc.want, name)
	}
	require.Empty(t, ai.events.events)
}

// A retried row whose customer is still missing stays to fix, waiting, and says so on the event.
func TestImportCustomerAccounts_RetryStillWaitingSaysSo(t *testing.T) {
	t.Parallel()
	ai := newAccountImport(t)
	row := held(t, bulkimport.KindCustomerAccounts, uuid.New(), "C9", 1, accountRow("C9", "1", ""))
	ai.held[row.RowID] = row
	res, err := ai.h.Handle(t.Context(), command.ImportCustomerAccountsCommand{
		TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor},
		Retry: &bulkimport.RetryOf{Rows: []bulkimport.RowRef{{RowID: row.RowID, Version: 1}}},
	})
	require.NoError(t, err)
	require.Equal(t, []bulkimport.State{bulkimport.StateToFix}, states(res))
	evt, _ := chunkEvent[integrationevents.CustomerAccountsImportedV1](ai.events.events)
	require.Empty(t, evt.Holds, "a retried row is in the inbox already")
	require.Equal(t, bulkimport.StateToFix, evt.Retried[0].State)
	require.Equal(t, &bulkimport.Ref{Kind: bulkimport.KindCustomers, SourceKey: "C9"}, evt.Retried[0].WaitingFor)
}

func mustAccount(t *testing.T, ai *accountImport, lead string) *customeraccount.Account {
	t.Helper()
	a, err := ai.accounts.GetByID(t.Context(), custTenant, lead)
	require.NoError(t, err)
	return a
}

// A customer who already has an account (set by hand, or landed by an earlier import under another key)
// is a clash of its own row: to fix, naming the account's customer. The rest of the chunk lands, and a
// re-run does not turn into a 409 for ever.
func TestImportCustomerAccounts_ACustomerWithAnAccountIsAClash(t *testing.T) {
	t.Parallel()
	ai := newAccountImport(t)
	ten := 10
	require.NoError(t, ai.accounts.UpdateByID(t.Context(), custTenant, leadL1, -1, func(a *customeraccount.Account) (bool, error) {
		return true, a.Change(customeraccount.ChangeInput{TermsDays: &ten, Hold: customeraccount.HoldAuto, Reason: "set by hand",
			By: "01923400-0000-7000-8000-cccccccc00a2", Now: custAt})
	}))

	res := ai.run(t, false, accountRow("C1", "50000", "45"), accountRow("C2", "", ""))
	require.Equal(t, []bulkimport.State{bulkimport.StateToFix, bulkimport.StateCreated}, states(res))
	require.Len(t, res.Rows[0].Reasons, 1)
	require.Equal(t, bulkimport.CodeClashesWith, res.Rows[0].Reasons[0].Code)
	require.Equal(t, leadL1, res.Rows[0].Reasons[0].RecordID, "names the customer whose account is there")

	a, err := ai.accounts.GetByID(t.Context(), custTenant, leadL1)
	require.NoError(t, err)
	require.Equal(t, 10, *a.TermsDays(), "the hand-set account is not touched")

	dry := ai.run(t, true, accountRow("C1", "50000", "45"))
	require.Equal(t, []bulkimport.State{bulkimport.StateToFix}, states(dry), "a dry run says the same")
}

// Two keys of one chunk that name one customer: the second is a clash with the first row.
func TestImportCustomerAccounts_TwoKeysOfOneCustomerClashInTheChunk(t *testing.T) {
	t.Parallel()
	ai := newAccountImport(t)
	ai.customers["C1-again"] = leadL1

	res := ai.run(t, false, accountRow("C1", "", ""), accountRow("C1-again", "", ""))
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated, bulkimport.StateToFix}, states(res))
	require.Equal(t, bulkimport.CodeClashesWith, res.Rows[1].Reasons[0].Code)
	require.Equal(t, &bulkimport.Ref{Kind: bulkimport.KindCustomerAccounts, SourceKey: "C1"}, res.Rows[1].Reasons[0].Ref)
}

// A release lands the rows a person left alone and refuses what the kernel cannot place: a row the inbox does
// not hold (or of another kind) fails the release closed, retryable, and a kind outside the release's cascade
// is refused for good. A row edited since is the person's: skipped, the others land.
func TestImportCustomerAccounts_AReleaseFailsClosedOnAMissingRowAndSkipsAMovedOne(t *testing.T) {
	t.Parallel()
	ai := newAccountImport(t)
	imp := uuid.New()
	open := held(t, bulkimport.KindCustomerAccounts, imp, "C1", 2, accountRow("C1", "1", ""))
	moved := held(t, bulkimport.KindCustomerAccounts, imp, "C2", 5, accountRow("C2", "1", ""))
	other := held(t, bulkimport.KindOpeningReceivables, imp, "C1", 2, accountRow("C1", "1", ""))
	for _, r := range []bulkimport.HeldRowView{open, moved, other} {
		ai.held[r.RowID] = r
	}
	release := func(cascade []bulkimport.Kind, refs ...bulkimport.RowRef) error {
		_, err := ai.h.Handle(t.Context(), command.ImportCustomerAccountsCommand{
			TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor}, Released: true, ChunkID: uuid.New(),
			Retry: &bulkimport.RetryOf{Rows: refs, CascadeKinds: cascade},
		})
		return err
	}
	cascade := []bulkimport.Kind{bulkimport.KindCustomerAccounts}

	require.ErrorIs(t, release(cascade, bulkimport.RowRef{RowID: uuid.New(), Version: 1}), bulkimport.ErrReleasedRowAbsent)
	require.ErrorIs(t, release(cascade, bulkimport.RowRef{RowID: other.RowID, Version: 2}), bulkimport.ErrReleasedRowAbsent)
	require.ErrorIs(t, release(nil, bulkimport.RowRef{RowID: open.RowID, Version: 2}), bulkimport.ErrReleaseOutsideCascade)
	require.Empty(t, ai.events.events, "nothing landed")

	require.NoError(t, release(cascade, bulkimport.RowRef{RowID: open.RowID, Version: 2}, bulkimport.RowRef{RowID: moved.RowID, Version: 4}))
	require.Len(t, ai.accounts.Registered(), 1, "the edited row stays in the inbox, the other lands")
}
