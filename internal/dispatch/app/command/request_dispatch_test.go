package command_test

import (
	"context"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
	"github.com/stretchr/testify/require"
	"sync"
	"testing"
	"time"
)

const stallAfter = messaging.SagaStallAfter

// fakeAddress is CRM's answer: the customer's address facts. It counts its reads and notes the lead asked
// for; the handler reads it before the note's own transaction (never inside one).
type fakeAddress struct {
	mu    sync.Mutex
	facts command.AddressFacts
	err   error
	reads int
	asked string
}

func (f *fakeAddress) AddressFacts(_ context.Context, _ tenancy.ID, leadID string) (command.AddressFacts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	f.asked = leadID
	return f.facts, f.err
}

// addressed is a customer with an address and a pincode.
var addressed = command.AddressFacts{Name: "City Medicos", HasAddress: true, HasPincode: true}

func newRequestHandler(repo consignmentnote.Repository, address command.CustomerAddressReader, now func() time.Time) command.RequestDispatchHandler {
	return command.NewRequestDispatchHandler(repo, address, ewayRule(false), func() string { return ids.NewV7().String() }, now, messaging.SagaStalled)
}

// ewayRule is the company's e-way setting: true blocks.
type ewayRule bool

func (r ewayRule) EwayBlocks(context.Context, tenancy.ID) (bool, error) { return bool(r), nil }

func TestRequestDispatch_ABlockingCompanyRefusesUntilTheEwayRuleIsMet(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	blocking := command.NewRequestDispatchHandler(repo, &fakeAddress{facts: addressed}, ewayRule(true), func() string { return ids.NewV7().String() }, fixedNow, messaging.SagaStalled)

	require.ErrorIs(t, blocking.Handle(t.Context(), requestCmd(tID, cnID, actor)), consignmentnote.ErrInvoicePending)
	requireStatus(t, repo, tID, cnID, consignmentnote.StatusPending)

	record := command.NewRecordEwayBillHandler(repo, fixedNow)
	require.NoError(t, record.Handle(t.Context(), command.RecordEwayBillCommand{TenantID: tID, ConsignmentNoteID: cnID, By: actor,
		Bill: consignmentnote.EwayBill{Number: "123456789012", Date: fixedNow().Truncate(24 * time.Hour), ValidUntil: fixedNow().Truncate(24 * time.Hour)}}))
	require.NoError(t, blocking.Handle(t.Context(), requestCmd(tID, cnID, actor)))
	requireStatus(t, repo, tID, cnID, consignmentnote.StatusDispatching)
}

func requestCmd(tID tenancy.ID, cnID consignmentnote.ID, actor memberid.ID) command.RequestDispatchCommand {
	return command.RequestDispatchCommand{TenantID: tID, ConsignmentNoteID: cnID, DocketNumber: "BDX-1", RequestedBy: actor}
}

func requireStatus(t *testing.T, repo consignmentnote.Repository, tID tenancy.ID, cnID consignmentnote.ID, want consignmentnote.Status) {
	t.Helper()
	got, err := repo.GetByID(t.Context(), tID, cnID)
	require.NoError(t, err)
	require.Equal(t, want, got.Status())
}

func requestedEvents(repo *consignmentnotetest.FakeRepository) []consignmentnote.DispatchRequestedEvent {
	var out []consignmentnote.DispatchRequestedEvent
	for _, e := range repo.DrainedEvents {
		if r, ok := e.(consignmentnote.DispatchRequestedEvent); ok {
			out = append(out, r)
		}
	}
	return out
}

func TestRequestDispatch_StartsOneAttemptAndAsksForTheCustomersAddress(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	address := &fakeAddress{facts: addressed}
	repo.DrainedEvents = nil

	require.NoError(t, newRequestHandler(repo, address, fixedNow).Handle(t.Context(), requestCmd(tID, cnID, actor)))

	got, err := repo.GetByID(t.Context(), tID, cnID)
	require.NoError(t, err)
	require.Equal(t, consignmentnote.StatusDispatching, got.Status())
	require.Equal(t, "BDX-1", got.DocketNumber())
	require.Equal(t, got.CustomerLeadID().String(), address.asked)
	evs := requestedEvents(repo)
	require.Len(t, evs, 1)
	require.Equal(t, got.DispatchAttemptID(), evs[0].AttemptID)
	require.Equal(t, actor, evs[0].RequestedBy)
}

func TestRequestDispatch_AddressIsCheckedBeforeAnythingMoves(t *testing.T) {
	t.Parallel()
	for name, facts := range map[string]command.AddressFacts{
		"no address": {Name: "City Medicos", HasPincode: true},
		"no pincode": {Name: "City Medicos", HasAddress: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := consignmentnotetest.NewFakeRepository()
			tID, cnID, actor := seedPending(t, repo)
			repo.DrainedEvents = nil

			err := newRequestHandler(repo, &fakeAddress{facts: facts}, fixedNow).Handle(t.Context(), requestCmd(tID, cnID, actor))

			var missing *completeness.MissingError
			require.ErrorAs(t, err, &missing)
			require.Equal(t, completeness.ActionDispatch, missing.Action)
			requireStatus(t, repo, tID, cnID, consignmentnote.StatusPending)
			require.Empty(t, repo.DrainedEvents, "a refused request records no event")
		})
	}
}

func TestRequestDispatch_ADocketTheNoteRefusesIsRefusedBeforeTheAddressIsRead(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	address := &fakeAddress{facts: addressed}

	cmd := requestCmd(tID, cnID, actor)
	cmd.DocketNumber = " "
	err := newRequestHandler(repo, address, fixedNow).Handle(t.Context(), cmd)

	require.ErrorIs(t, err, consignmentnote.ErrInvalid)
	require.Zero(t, address.reads)
	requireStatus(t, repo, tID, cnID, consignmentnote.StatusPending)
}

func TestRequestDispatch_AnUnknownNoteIsNotFound(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, _, actor := seedPending(t, repo)
	err := newRequestHandler(repo, &fakeAddress{facts: addressed}, fixedNow).Handle(t.Context(),
		requestCmd(tID, consignmentnote.ID(ids.NewV7().String()), actor))
	require.ErrorIs(t, err, consignmentnote.ErrNotFound)
}

func TestRequestDispatch_ARefusedAddressReadFailsTheRequest(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	boom := errors.New("crm is down")
	err := newRequestHandler(repo, &fakeAddress{err: boom}, fixedNow).Handle(t.Context(), requestCmd(tID, cnID, actor))
	require.ErrorIs(t, err, boom)
	requireStatus(t, repo, tID, cnID, consignmentnote.StatusPending)
}

func TestRequestDispatch_ASecondPressWhileDispatchingStartsNothing(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	h := newRequestHandler(repo, &fakeAddress{facts: addressed}, fixedNow)
	require.NoError(t, h.Handle(t.Context(), requestCmd(tID, cnID, actor)))
	first, _ := repo.GetByID(t.Context(), tID, cnID)
	attempt := first.DispatchAttemptID()
	before := len(requestedEvents(repo))

	require.NoError(t, h.Handle(t.Context(), requestCmd(tID, cnID, actor)))

	got, _ := repo.GetByID(t.Context(), tID, cnID)
	require.Equal(t, attempt, got.DispatchAttemptID())
	require.Len(t, requestedEvents(repo), before, "no second request is sent while the first is fresh")

	other := requestCmd(tID, cnID, actor)
	other.DocketNumber = "BDX-OTHER"
	require.ErrorIs(t, h.Handle(t.Context(), other), consignmentnote.ErrDispatchInProgress)
}

func TestRequestDispatch_AStalledAttemptIsSentAgainWithTheSameID(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	clock := fixedNow()
	now := func() time.Time { return clock }
	h := newRequestHandler(repo, &fakeAddress{facts: addressed}, now)
	require.NoError(t, h.Handle(t.Context(), requestCmd(tID, cnID, actor)))
	first, _ := repo.GetByID(t.Context(), tID, cnID)
	attempt := first.DispatchAttemptID()

	clock = clock.Add(stallAfter) // the bound counts in (messaging.SagaStalled)
	require.NoError(t, h.Handle(t.Context(), requestCmd(tID, cnID, actor)))

	evs := requestedEvents(repo)
	require.Len(t, evs, 2)
	require.Equal(t, attempt, evs[1].AttemptID)
	got, _ := repo.GetByID(t.Context(), tID, cnID)
	require.Equal(t, attempt, got.DispatchAttemptID())
}

func TestRequestDispatch_AFailedNoteStartsANewAttempt(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	h := newRequestHandler(repo, &fakeAddress{facts: addressed}, fixedNow)
	require.NoError(t, h.Handle(t.Context(), requestCmd(tID, cnID, actor)))
	first, _ := repo.GetByID(t.Context(), tID, cnID)
	firstAttempt := first.DispatchAttemptID()
	require.NoError(t, command.NewFailDispatchHandler(fakeUoW{}, repo, &consignmentnotetest.FakeOrderNotesLocker{}, consignmentnotetest.NewFakeReopenRepository(), fixedNow).Handle(t.Context(), command.FailDispatchCommand{
		TenantID: tID, ConsignmentNoteID: cnID, AttemptID: firstAttempt, Code: consignmentnote.FailureOrderNotInvoiced,
	}))
	requireStatus(t, repo, tID, cnID, consignmentnote.StatusDispatchFailed)

	require.NoError(t, h.Handle(t.Context(), requestCmd(tID, cnID, actor)))

	got, _ := repo.GetByID(t.Context(), tID, cnID)
	require.Equal(t, consignmentnote.StatusDispatching, got.Status())
	require.NotEqual(t, firstAttempt, got.DispatchAttemptID())
}

// lockingRepo is the fake with the row lock of the real repository: UpdateByID serialises, as FOR UPDATE does.
type lockingRepo struct {
	mu   sync.Mutex
	repo *consignmentnotetest.FakeRepository
}

func (l *lockingRepo) Add(ctx context.Context, cn *consignmentnote.ConsignmentNote) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.repo.Add(ctx, cn)
}

func (l *lockingRepo) GetByID(ctx context.Context, tID tenancy.ID, id consignmentnote.ID) (*consignmentnote.ConsignmentNote, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cn, err := l.repo.GetByID(ctx, tID, id)
	if err != nil {
		return nil, err
	}
	read := *cn // a copy, as the real repository hydrates: the fake's aggregate is mutated by UpdateByID
	return &read, nil
}

func (l *lockingRepo) GetByOrderID(ctx context.Context, tID tenancy.ID, o consignmentnote.OrderID) (*consignmentnote.ConsignmentNote, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.repo.GetByOrderID(ctx, tID, o)
}

func (l *lockingRepo) UpdateByID(ctx context.Context, tID tenancy.ID, id consignmentnote.ID, fn func(*consignmentnote.ConsignmentNote) (bool, error)) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.repo.UpdateByID(ctx, tID, id, fn)
}

func TestRequestDispatch_ConcurrentRequestsStartOneAttempt(t *testing.T) {
	t.Parallel()
	fake := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, fake)
	fake.DrainedEvents = nil
	repo := &lockingRepo{repo: fake}
	h := newRequestHandler(repo, &fakeAddress{facts: addressed}, fixedNow)

	var wg sync.WaitGroup
	errs := make([]error, 10)
	for i := range errs {
		wg.Go(func() { errs[i] = h.Handle(t.Context(), requestCmd(tID, cnID, actor)) })
	}
	wg.Wait()

	for _, err := range errs {
		require.NoError(t, err)
	}
	require.Len(t, requestedEvents(fake), 1, "ten presses start exactly one attempt")
	requireStatus(t, fake, tID, cnID, consignmentnote.StatusDispatching)
}

func membershipOf(id string) memberid.ID { return memberid.ID(id) }

// the order's pack t0, its reopen t1, its repack t2
var (
	packT0   = fixedNow().Add(-3 * time.Hour)
	reopenT1 = packT0.Add(time.Hour)
	repackT2 = reopenT1.Add(time.Hour)
)

// noteRig is one order's note, its create (the pack) and its withdraw (the reopen) over the same fakes.
type noteRig struct {
	notes    *consignmentnotetest.FakeRepository
	reopens  *consignmentnotetest.FakeReopenRepository
	lock     *consignmentnotetest.FakeOrderNotesLocker
	create   command.CreateConsignmentNoteHandler
	withdraw command.WithdrawForReopenHandler
	cmd      command.CreateConsignmentNoteCommand
}

func newNoteRig(t *testing.T) *noteRig {
	t.Helper()
	r := &noteRig{notes: consignmentnotetest.NewFakeRepository(), reopens: consignmentnotetest.NewFakeReopenRepository(),
		lock: &consignmentnotetest.FakeOrderNotesLocker{}, cmd: sampleCreateCmd()}
	r.create = command.NewCreateConsignmentNoteHandler(fakeUoW{}, r.notes, r.lock, r.reopens, consignmentnotetest.NewFakeCancellationRepository(), fixedNow,
		func() consignmentnote.ID { return consignmentnote.ID(ids.NewV7().String()) })
	r.withdraw = command.NewWithdrawForReopenHandler(fakeUoW{}, r.notes, r.lock, r.reopens)
	return r
}

// pack is the order_packed of the order at at, by carrier.
func (r *noteRig) pack(t *testing.T, at time.Time, carrier string) command.CreateConsignmentNoteResult {
	t.Helper()
	cmd := r.cmd
	cmd.PackedAt, cmd.RulesJudgedAt, cmd.CarrierName = at, at, carrier
	out, err := r.create.Handle(t.Context(), cmd)
	require.NoError(t, err)
	return out
}

func (r *noteRig) reopen(t *testing.T, at time.Time) bool {
	t.Helper()
	withdrew, err := r.withdraw.Handle(t.Context(), command.WithdrawForReopenCommand{TenantID: r.cmd.TenantID, OrderID: r.cmd.OrderID, ReopenedAt: at,
		By: r.cmd.CreatedByMembershipID})
	require.NoError(t, err)
	return withdrew
}

func (r *noteRig) note(t *testing.T) *consignmentnote.ConsignmentNote {
	t.Helper()
	cn, err := r.notes.GetByOrderID(t.Context(), r.cmd.TenantID, r.cmd.OrderID)
	require.NoError(t, err)
	return cn
}

// Apply credit plan 2 T8 (F7): the order's next pack, newer than the note's, refreshes a withdrawn note to pending with
// its own carrier, boxes, weight and pack time; the same pack redelivered changes nothing. One note per order.
func TestCreateConsignmentNote_RepackReopensAWithdrawnNote(t *testing.T) {
	t.Parallel()
	r := newNoteRig(t)
	first := r.pack(t, packT0, "BlueDart")
	require.True(t, r.reopen(t, reopenT1))
	require.Equal(t, consignmentnote.StatusWithdrawn, r.note(t).Status())

	again := r.pack(t, repackT2, "Delhivery")
	require.True(t, again.Repacked)
	require.True(t, again.AlreadyExisted)
	require.Equal(t, first.ConsignmentNoteID, again.ConsignmentNoteID, "one note per order")
	cn := r.note(t)
	require.Equal(t, consignmentnote.StatusPending, cn.Status())
	require.Equal(t, "Delhivery", cn.CarrierName())
	require.Equal(t, repackT2, cn.PackedAt())
	require.Nil(t, cn.WithdrawnAt())

	redelivered := r.pack(t, repackT2, "Delhivery")
	require.False(t, redelivered.Repacked, "a redelivered pack")
	require.True(t, redelivered.AlreadyExisted)
	require.Equal(t, repackT2, r.note(t).PackedAt())
	require.Len(t, r.notes.ByOrderID, 1)
}

// F7: a reopen that reaches Dispatch before the first pack's create (no note yet) is recorded; the late create of that
// older pack makes the note withdrawn, never a pending note for an order back at quotation.
func TestCreateConsignmentNote_PackOlderThanTheReopenStaysWithdrawn(t *testing.T) {
	t.Parallel()
	r := newNoteRig(t)
	require.False(t, r.reopen(t, reopenT1), "no note to withdraw yet")
	r.pack(t, packT0, "BlueDart")
	cn := r.note(t)
	require.Equal(t, consignmentnote.StatusWithdrawn, cn.Status())
	require.Equal(t, reopenT1, *cn.WithdrawnAt())
	require.Equal(t, packT0, cn.PackedAt())

	// the repack after the reopen makes it pending
	require.True(t, r.pack(t, repackT2, "Delhivery").Repacked)
	require.Equal(t, consignmentnote.StatusPending, r.note(t).Status())
}

// A pack after the recorded reopen creates the note pending; both writers take the order's note lock first.
func TestCreateConsignmentNote_PackAfterTheReopenIsPending(t *testing.T) {
	t.Parallel()
	r := newNoteRig(t)
	r.reopen(t, reopenT1)
	r.pack(t, repackT2, "Delhivery")
	require.Equal(t, consignmentnote.StatusPending, r.note(t).Status())
	require.Equal(t, []consignmentnote.OrderID{r.cmd.OrderID, r.cmd.OrderID}, r.lock.Locked, "the withdraw and the create each take the order's note lock first")
}

// The HTTP create has no pack moment: the note serves a pack of now, and a second create answers the note as it is.
func TestCreateConsignmentNote_TheRouteNeverRepacks(t *testing.T) {
	t.Parallel()
	r := newNoteRig(t)
	cmd := r.cmd
	_, err := r.create.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, fixedNow(), r.note(t).PackedAt())
	cmd.CarrierName = "Delhivery"
	out, err := r.create.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.True(t, out.AlreadyExisted)
	require.False(t, out.Repacked)
	require.Equal(t, "BlueDart", r.note(t).CarrierName())
}

// A withdrawn note is never dispatched: the request is refused as for a failed note.
func TestRequestDispatch_RefusesAWithdrawnNote(t *testing.T) {
	t.Parallel()
	r := newNoteRig(t)
	r.pack(t, packT0, "BlueDart")
	require.True(t, r.reopen(t, reopenT1))
	cn := r.note(t)
	err := newRequestHandler(r.notes, &fakeAddress{facts: addressed}, fixedNow).Handle(t.Context(),
		requestCmd(r.cmd.TenantID, cn.ID(), memberid.ID(ids.NewV7().String())))
	require.ErrorIs(t, err, consignmentnote.ErrInvalidTransition)
	requireStatus(t, r.notes, r.cmd.TenantID, cn.ID(), consignmentnote.StatusWithdrawn)
	require.Empty(t, requestedEvents(r.notes))
}

// seedPending writes a pending ConsignmentNote into the fake repo
// + returns (tenantID, cnID, actor) for the test to drive transitions.
func seedPending(t *testing.T, repo *consignmentnotetest.FakeRepository) (tenancy.ID, consignmentnote.ID, memberid.ID) {
	t.Helper()
	tID := tenancy.ID(ids.NewV7().String())
	actor := memberid.ID(ids.NewV7().String())
	cn, err := consignmentnote.New(consignmentnote.NewInput{
		ID:                    consignmentnote.ID(ids.NewV7().String()),
		TenantID:              tID,
		OrderID:               consignmentnote.OrderID(ids.NewV7().String()),
		CustomerLeadID:        consignmentnote.LeadID(ids.NewV7().String()),
		CarrierName:           "BlueDart",
		BoxCount:              3,
		WeightGrams:           7500,
		CreatedByMembershipID: actor,
		Now:                   fixedNow(),
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), cn))
	return tID, cn.ID(), actor
}
