package command_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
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

func (f *fakeAddress) AddressFacts(_ context.Context, _ tenant.ID, leadID string) (command.AddressFacts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	f.asked = leadID
	return f.facts, f.err
}

// addressed is a customer with an address and a pincode.
var addressed = command.AddressFacts{Name: "City Medicos", HasAddress: true, HasPincode: true}

func newRequestHandler(repo consignmentnote.Repository, address command.CustomerAddressReader, now func() time.Time) command.RequestDispatchHandler {
	return command.NewRequestDispatchHandler(repo, address, func() string { return ids.NewV7().String() }, now, messaging.SagaStalled)
}

func requestCmd(tID tenant.ID, cnID consignmentnote.ID, actor membership.ID) command.RequestDispatchCommand {
	return command.RequestDispatchCommand{TenantID: tID, ConsignmentNoteID: cnID, DocketNumber: "BDX-1", RequestedBy: actor}
}

func requireStatus(t *testing.T, repo consignmentnote.Repository, tID tenant.ID, cnID consignmentnote.ID, want consignmentnote.Status) {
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

func (l *lockingRepo) GetByID(ctx context.Context, tID tenant.ID, id consignmentnote.ID) (*consignmentnote.ConsignmentNote, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cn, err := l.repo.GetByID(ctx, tID, id)
	if err != nil {
		return nil, err
	}
	read := *cn // a copy, as the real repository hydrates: the fake's aggregate is mutated by UpdateByID
	return &read, nil
}

func (l *lockingRepo) GetByOrderID(ctx context.Context, tID tenant.ID, o consignmentnote.OrderID) (*consignmentnote.ConsignmentNote, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.repo.GetByOrderID(ctx, tID, o)
}

func (l *lockingRepo) UpdateByID(ctx context.Context, tID tenant.ID, id consignmentnote.ID, fn func(*consignmentnote.ConsignmentNote) (bool, error)) error {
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

func membershipOf(id string) membership.ID { return membership.ID(id) }
