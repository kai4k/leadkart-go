package command_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// requesterOver answers each lead with the error it was given (nil: a purchase), and remembers what it was asked, in order.
type requesterOver struct {
	answers map[platformlead.ID]error
	asked   []command.RequestPurchaseCommand
}

func (r *requesterOver) Handle(_ context.Context, cmd command.RequestPurchaseCommand) (command.RequestPurchaseResult, error) {
	r.asked = append(r.asked, cmd)
	if err := r.answers[cmd.PlatformLeadID]; err != nil {
		return command.RequestPurchaseResult{}, err
	}
	return command.RequestPurchaseResult{PurchaseID: platformlead.PurchaseID("p-" + cmd.PlatformLeadID.String())}, nil
}

// capacityOf is a company's room to buy: what its allowance and its day still hold (nil: no limit).
type capacityOf struct{ allowance, daily *int }

func (c capacityOf) Capacity(context.Context, platformlead.TenantID) (command.Capacity, error) {
	return command.Capacity{AllowanceLeft: c.allowance, DailyLeft: c.daily}, nil
}

func leadIDs(n int) []platformlead.ID {
	out := make([]platformlead.ID, n)
	for i := range out {
		out[i] = platformlead.ID(ids.NewV7().String())
	}
	return out
}

func checkoutOf(leads []platformlead.ID) command.CheckoutCommand {
	return command.CheckoutCommand{TenantID: "t", MembershipID: "m", LeadIDs: leads, AssignToMembershipID: unverifiedcontact.MembershipID("a")}
}

// Each line answers on its own: a refusal of one lead never stops the others, the order is the order given, and the assignee goes
// with every request.
func TestCheckout_PerLineResults(t *testing.T) {
	t.Parallel()
	l := leadIDs(6)
	r := &requesterOver{answers: map[platformlead.ID]error{
		l[1]: platformlead.ErrSoldOut, l[2]: platformlead.ErrAlreadyOwned, l[3]: platformlead.ErrPurchasePending,
		l[4]: command.ErrLeadNotFound, l[5]: fmt.Errorf("request purchase: %w", platformlead.ErrUnlisted),
	}}
	out, err := command.NewCheckoutHandler(r, capacityOf{}).Handle(t.Context(), checkoutOf(l))
	require.NoError(t, err)
	want := []string{command.LineRequested, command.LineLeadSoldOut, command.LineAlreadyOwned, command.LinePurchasePending, command.LineLeadNotFound, command.LineLeadNotFound}
	require.Len(t, out.Lines, len(want))
	for i, line := range out.Lines {
		require.Equal(t, l[i], line.LeadID)
		require.Equal(t, want[i], line.Result, "line %d", i)
	}
	require.Equal(t, platformlead.PurchaseID("p-"+l[0].String()), out.Lines[0].PurchaseID)
	require.Empty(t, out.Lines[1].PurchaseID)
	require.Len(t, r.asked, 6, "every line is asked, in order")
	for i, c := range r.asked {
		require.Equal(t, l[i], c.PlatformLeadID)
		require.Equal(t, unverifiedcontact.MembershipID("a"), c.AssignToMembershipID)
	}
}

// A failure that is no line's refusal stops the checkout and is returned: the lines already requested are not hidden by a made-up result.
func TestCheckout_AnUnknownFailureIsReturned(t *testing.T) {
	t.Parallel()
	l := leadIDs(2)
	boom := errors.New("database away")
	_, err := command.NewCheckoutHandler(&requesterOver{answers: map[platformlead.ID]error{l[1]: boom}}, capacityOf{}).Handle(t.Context(), checkoutOf(l))
	require.ErrorIs(t, err, boom)
}

// The account is asked once; lines past what its allowance (or its day) holds are not requested and answer why.
func TestCheckout_StopsAtTheAllowance(t *testing.T) {
	t.Parallel()
	two, one := 2, 1
	l := leadIDs(4)
	r := &requesterOver{}
	out, err := command.NewCheckoutHandler(r, capacityOf{allowance: &two}).Handle(t.Context(), checkoutOf(l))
	require.NoError(t, err)
	require.Equal(t, []string{command.LineRequested, command.LineRequested, command.LineAllowanceExhausted, command.LineAllowanceExhausted}, resultsOf(out))
	require.Len(t, r.asked, 2, "no slot is taken past the allowance")

	r = &requesterOver{answers: map[platformlead.ID]error{l[0]: platformlead.ErrSoldOut}}
	out, err = command.NewCheckoutHandler(r, capacityOf{allowance: &two, daily: &one}).Handle(t.Context(), checkoutOf(l))
	require.NoError(t, err)
	require.Equal(t, []string{command.LineLeadSoldOut, command.LineRequested, command.LineDailyCapReached, command.LineDailyCapReached}, resultsOf(out),
		"a sold-out line takes none of the room; the day's cap stops the third")
}

func resultsOf(out command.CheckoutResult) []string {
	got := make([]string, len(out.Lines))
	for i, l := range out.Lines {
		got[i] = l.Result
	}
	return got
}

// A cart is one to fifty distinct leads; anything else is refused before the account is asked or a slot taken.
func TestCheckout_DistinctAndBounded(t *testing.T) {
	t.Parallel()
	l := leadIDs(51)
	for name, lines := range map[string][]platformlead.ID{
		"none": nil, "51": l, "a repeated id": {l[0], l[1], l[0]},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &requesterOver{}
			_, err := command.NewCheckoutHandler(r, capacityOf{}).Handle(t.Context(), checkoutOf(lines))
			require.ErrorIs(t, err, platformlead.ErrInvalid)
			fe, ok := fieldcheck.Of(err)
			require.True(t, ok)
			require.Equal(t, "lead_ids", fe.Field)
			require.Equal(t, "invalid_lines", fe.Code)
			require.Empty(t, r.asked)
		})
	}
	out, err := command.NewCheckoutHandler(&requesterOver{}, capacityOf{}).Handle(t.Context(), checkoutOf(l[:50]))
	require.NoError(t, err)
	require.Len(t, out.Lines, 50, "fifty is the most")
}

// Purchases requested earlier whose charge has not landed already hold the room: a second checkout sent before the first one's charges
// finds the allowance as the first left it.
func TestCheckout_RoomIsWhatPendingPurchasesLeave(t *testing.T) {
	t.Parallel()
	three := 3
	l := leadIDs(3)
	r := &requesterOver{}
	out, err := command.NewCheckoutHandler(r, pendingRoom{allowance: &three, pending: 2}).Handle(t.Context(), checkoutOf(l))
	require.NoError(t, err)
	require.Equal(t, []string{command.LineRequested, command.LineAllowanceExhausted, command.LineAllowanceExhausted}, resultsOf(out))
	require.Len(t, r.asked, 1)
}

type pendingRoom struct {
	allowance *int
	pending   int
}

func (p pendingRoom) Capacity(context.Context, platformlead.TenantID) (command.Capacity, error) {
	return command.Capacity{AllowanceLeft: p.allowance, Pending: p.pending}, nil
}

// stopsAt fails the request of one lead, as a database going away half way through a cart does.
type stopsAt struct {
	command.PurchaseRequester
	lead platformlead.ID
}

func (s stopsAt) Handle(ctx context.Context, cmd command.RequestPurchaseCommand) (command.RequestPurchaseResult, error) {
	if cmd.PlatformLeadID == s.lead {
		return command.RequestPurchaseResult{}, errors.New("database away")
	}
	return s.PurchaseRequester.Handle(ctx, cmd)
}

// A checkout is one transaction a lead and takes no command claim: a cart that stopped half way is sent again, the leads already
// requested are refused by their own state and the rest are requested.
func TestCheckout_ResendFinishesTheCartAndBuysNothingTwice(t *testing.T) {
	t.Parallel()
	saga := newSaga(t)
	l := []platformlead.ID{seedAvailableLead(t, saga.leads), seedAvailableLead(t, saga.leads), seedAvailableLead(t, saga.leads)}

	cart := checkoutOf(l)
	cart.TenantID, cart.MembershipID = platformlead.TenantID(ids.NewV7().String()), unverifiedcontact.MembershipID(ids.NewV7().String())
	cart.AssignToMembershipID = unverifiedcontact.MembershipID(ids.NewV7().String())

	_, err := command.NewCheckoutHandler(stopsAt{saga.request, l[2]}, capacityOf{}).Handle(t.Context(), cart)
	require.Error(t, err)

	out, err := command.NewCheckoutHandler(saga.request, capacityOf{}).Handle(t.Context(), cart)
	require.NoError(t, err)
	require.Equal(t, []string{command.LinePurchasePending, command.LinePurchasePending, command.LineRequested}, resultsOf(out))
}
