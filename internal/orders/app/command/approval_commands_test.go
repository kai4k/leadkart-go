package command_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval/approvaltest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff/writeofftest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

func (w *world) bulkApprove(c approval.Caller, note string, ids ...approval.ID) (command.BulkApproveResult, error) {
	return w.bulkApproveIn(w.t.Context(), c, note, ids...)
}

func (w *world) bulkApproveIn(ctx context.Context, c approval.Caller, note string, ids ...approval.ID) (command.BulkApproveResult, error) {
	decide := command.NewDecideApprovalHandler(fakeUoW{}, w.money, w.approvals, w.team, w.policy, w.orders, w.writeOffs, w.balances, w.numbers, now,
		func() writeoff.ID { return writeoff.ID(uuid.NewString()) })
	return command.NewBulkApproveHandler(decide).Handle(ctx, command.BulkApproveCommand{TenantID: w.tid, RequestIDs: ids, Note: note, Caller: c})
}

func (w *world) pendingDiscount() approval.ID {
	w.t.Helper()
	id, err := w.askDiscount(w.quote(1000))
	require.NoError(w.t, err)
	return id
}

// TestBulkApprove_SkipsDecided: of a selection, the requests already decided are skipped with their
// reason and the rest are approved, each on its own.
func TestBulkApprove_SkipsDecided(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	by := caller(manager, 20, approval.KindDiscount)
	rejected, withdrawn := w.pendingDiscount(), w.pendingDiscount()
	first, second := w.pendingDiscount(), w.pendingDiscount()
	require.NoError(t, w.decide(rejected, by, command.ActionReject, "too low a margin"))
	require.NoError(t, w.decide(withdrawn, caller(rep, 50), command.ActionWithdraw, ""))
	missing := approval.ID(uuid.NewString())

	res, err := w.bulkApprove(by, " quarter-end push ", first, rejected, missing, first, withdrawn, second)
	require.NoError(t, err)

	require.Equal(t, []approval.ID{first, second}, res.Approved, "a repeated id is approved once")
	require.Len(t, res.Skipped, 3)
	for i, want := range []struct {
		id  approval.ID
		err error
	}{{rejected, approval.ErrInvalidTransition}, {missing, approval.ErrNotFound}, {withdrawn, approval.ErrInvalidTransition}} {
		require.Equal(t, want.id, res.Skipped[i].ID)
		require.ErrorIs(t, res.Skipped[i].Reason, want.err)
	}
	r, err := w.approvals.GetByID(t.Context(), w.tid, second)
	require.NoError(t, err)
	require.Equal(t, approval.StateApproved, r.State())
	require.Equal(t, "quarter-end push", r.DecisionReason(), "the note is kept on the approved request")
}

func TestBulkApprove_SkipsWhatTheCallerMayNotDecide(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id := w.pendingDiscount()
	res, err := w.bulkApprove(caller(rep, 50, approval.KindDiscount), "", id)
	require.NoError(t, err)
	require.Empty(t, res.Approved)
	require.Len(t, res.Skipped, 1)
	require.ErrorIs(t, res.Skipped[0].Reason, approval.ErrSelfDecision)
}

// TestBulkApprove_StopsWhenTheCallerIsGone: a cancelled request decides no further item.
func TestBulkApprove_StopsWhenTheCallerIsGone(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id := w.pendingDiscount()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := w.bulkApproveIn(ctx, caller(manager, 20, approval.KindDiscount), "", id)
	require.ErrorIs(t, err, context.Canceled)
	r, err := w.approvals.GetByID(t.Context(), w.tid, id)
	require.NoError(t, err)
	require.Equal(t, approval.StatePending, r.State())
}

func TestBulkApprove_ABadNoteApprovesNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id := w.pendingDiscount()
	_, err := w.bulkApprove(caller(manager, 20, approval.KindDiscount), strings.Repeat("a", approval.MaxReasonChars+1), id)
	require.ErrorIs(t, err, approval.ErrInvalid)
	r, err := w.approvals.GetByID(t.Context(), w.tid, id)
	require.NoError(t, err)
	require.Equal(t, approval.StatePending, r.State())
}

func rankOf(v int) *int { return &v }

// fakeTeam is a reporting tree: Below[m] are the members under m (any depth).
type fakeTeam struct{ Below map[string][]string }

func (f fakeTeam) Subtree(_ context.Context, _ tenancy.ID, m string) ([]hierarchy.Node, error) {
	out := []hierarchy.Node{{ID: m}}
	for _, id := range f.Below[m] {
		out = append(out, hierarchy.Node{ID: id, Depth: 1})
	}
	return out, nil
}

// fakeBalances owes Billed on every order, less the write-offs posted.
type fakeBalances struct {
	Billed    int64
	writeOffs *writeofftest.FakeRepository
	NoInvoice bool
}

func (f fakeBalances) Outstanding(_ context.Context, _ tenancy.ID, oid order.ID) (string, int64, error) {
	if f.NoInvoice {
		return "", 0, command.ErrInvoiceNotFound
	}
	return "inv-" + oid.String(), f.Billed - f.writeOffs.TotalFor(oid.String()), nil
}

// world is a company with a rep under a team lead under a sales manager, and an accounts
// executive under an accounts manager.
type world struct {
	t         *testing.T
	tid       tenancy.ID
	quotes    *quotationtest.FakeRepository
	orders    *ordertest.FakeRepository
	approvals *approvaltest.FakeRepository
	writeOffs *writeofftest.FakeRepository
	numbers   *documentnumbertest.FakeAllocator
	catalog   *quotationtest.FakeCatalog
	policy    quotationtest.Policy
	team      fakeTeam
	balances  fakeBalances
	money     *fakeMoneyLock
}

const (
	rep, lead, manager, peerLead = "11111111-0000-7000-8000-000000000001", "11111111-0000-7000-8000-000000000002", "11111111-0000-7000-8000-000000000003", "11111111-0000-7000-8000-000000000004"
	accExec, accManager          = "11111111-0000-7000-8000-000000000005", "11111111-0000-7000-8000-000000000006"
)

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{
		t: t, tid: tenancy.ID(uuid.NewString()),
		quotes: quotationtest.NewFakeRepository(), orders: ordertest.NewFakeRepository(),
		approvals: approvaltest.NewFakeRepository(), writeOffs: writeofftest.NewFakeRepository(),
		numbers: documentnumbertest.NewFakeAllocator(), catalog: quotationtest.NewFakeCatalog(),
		money: &fakeMoneyLock{},
		team: fakeTeam{Below: map[string][]string{
			lead: {rep}, manager: {lead, rep, peerLead}, accManager: {accExec},
		}},
	}
	w.balances = fakeBalances{Billed: 100000, writeOffs: w.writeOffs}
	return w
}

func caller(id string, rank int, perms ...approval.Kind) approval.Caller {
	return approval.Caller{
		MembershipID: memberid.ID(id), Rank: rankOf(rank),
		MayApprove: func(k approval.Kind) bool {
			for _, p := range perms {
				if p == k {
					return true
				}
			}
			return false
		},
	}
}

func (w *world) quote(discountBps int32) quotation.ID {
	w.t.Helper()
	id, err := command.NewCreateQuotationHandler(fakeUoW{}, w.quotes, w.numbers, w.catalog, w.policy, quotationtest.SupplyStates{}, std30(), now, qID).Handle(w.t.Context(), command.CreateQuotationCommand{
		TenantID: w.tid, CustomerLeadID: uuid.NewString(), CreatedByMembershipID: rep,
		Items: []command.QuotationLine{{ProductID: uuid.NewString(), Quantity: 2, DiscountBps: discountBps}},
	})
	require.NoError(w.t, err)
	return id
}

func (w *world) convert(id quotation.ID, by string, rank int) error {
	_, err := command.NewApproveQuotationHandler(fakeUoW{}, w.quotes, w.orders, w.approvals, w.numbers, w.policy, noSellers, now, oID).Handle(w.t.Context(), command.ApproveQuotationCommand{
		TenantID: w.tid, QuotationID: id, ApprovedByMembership: memberid.ID(by), ApproverRank: rankOf(rank),
	})
	return err
}

func (w *world) askDiscount(id quotation.ID) (approval.ID, error) {
	return command.NewRequestDiscountApprovalHandler(fakeUoW{}, w.quotes, w.approvals, w.policy, now, func() approval.ID { return approval.ID(uuid.NewString()) }).
		Handle(w.t.Context(), command.RequestDiscountApprovalCommand{TenantID: w.tid, QuotationID: id, Requester: caller(rep, 50), Reason: "matching the distributor's rate"})
}

func (w *world) decide(id approval.ID, c approval.Caller, action command.DecideAction, reason string) error {
	return command.NewDecideApprovalHandler(fakeUoW{}, w.money, w.approvals, w.team, w.policy, w.orders, w.writeOffs, w.balances, w.numbers, now,
		func() writeoff.ID { return writeoff.ID(uuid.NewString()) }).
		Handle(w.t.Context(), command.DecideApprovalCommand{TenantID: w.tid, RequestID: id, Action: action, Reason: reason, Caller: c})
}

func (w *world) revise(id quotation.ID, discountBps int32) {
	w.t.Helper()
	q, err := w.quotes.GetByID(w.t.Context(), w.tid, id)
	require.NoError(w.t, err)
	require.NoError(w.t, command.NewReviseQuotationHandler(fakeUoW{}, w.quotes, w.approvals, w.catalog, w.policy, quotationtest.SupplyStates{}, std30(), now).Handle(w.t.Context(), command.ReviseQuotationCommand{
		TenantID: w.tid, QuotationID: id, CustomerLeadID: q.CustomerLeadID().String(), RevisedByMembership: rep,
		Items: []command.QuotationLine{{ProductID: uuid.NewString(), Quantity: 1, DiscountBps: discountBps}},
	}))
}

// TestQuotationLines_ArePricedFromTheProductMaster: the caller's line names a product, a quantity and
// a discount; MRP, list rate, sale rate, GST, SKU and name are the catalogue's.
func TestQuotationLines_ArePricedFromTheProductMaster(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	pid := uuid.NewString()
	w.catalog.Prices[pid] = quotation.CatalogPrice{ProductID: pid, SKU: "PCM-650", Name: "Paracetamol 650", Active: true, MrpPaise: 3000, DefaultSaleRatePaise: 2500, GstRateBps: 1800, GSTRateSet: true, HSN: "30049099"}
	id, err := command.NewCreateQuotationHandler(fakeUoW{}, w.quotes, w.numbers, w.catalog, w.policy, quotationtest.SupplyStates{}, std30(), now, qID).Handle(t.Context(), command.CreateQuotationCommand{
		TenantID: w.tid, CustomerLeadID: uuid.NewString(), CreatedByMembershipID: rep,
		Items: []command.QuotationLine{{ProductID: pid, Quantity: 4, DiscountBps: 400}},
	})
	require.NoError(t, err)
	q, _ := w.quotes.GetByID(t.Context(), w.tid, id)
	li := q.CurrentRevision().Items[0]
	require.Equal(t, quotation.LineItem{
		ProductID: pid, SKU: "PCM-650", Description: "Paracetamol 650", Quantity: 4,
		UnitMrpPaise: 3000, ListRatePaise: 2500, DiscountBps: 400, UnitSalePaise: 2400, GstRateBps: 1800, HSN: "30049099",
	}, li)
	require.Equal(t, 1, w.catalog.Calls, "one catalogue read per command")
}

func TestQuotationLines_RefuseWhatTheCatalogueDoesNotHold(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.catalog.Strict = true
	inactive := uuid.NewString()
	w.catalog.Prices[inactive] = quotation.CatalogPrice{ProductID: inactive, SKU: "OLD", Name: "Old", MrpPaise: 100}
	create := command.NewCreateQuotationHandler(fakeUoW{}, w.quotes, w.numbers, w.catalog, w.policy, quotationtest.SupplyStates{}, std30(), now, qID)
	for name, tc := range map[string]struct {
		product string
		want    error
	}{
		"an unknown product":  {uuid.NewString(), quotation.ErrProductNotFound},
		"an inactive product": {inactive, quotation.ErrProductInactive},
	} {
		_, err := create.Handle(t.Context(), command.CreateQuotationCommand{
			TenantID: w.tid, CustomerLeadID: uuid.NewString(), CreatedByMembershipID: rep,
			Items: []command.QuotationLine{{ProductID: tc.product, Quantity: 1}},
		})
		require.ErrorIs(t, err, tc.want, name)
	}
	require.Empty(t, w.quotes.Store)
}

func TestQuotationLines_FollowTheCompanyDiscountRules(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.policy = quotationtest.Policy{Set: func(p *commercepolicy.Policy) { p.Pricing.DiscountMaxBps = 1500 }}
	create := command.NewCreateQuotationHandler(fakeUoW{}, w.quotes, w.numbers, w.catalog, w.policy, quotationtest.SupplyStates{}, std30(), now, qID)
	_, err := create.Handle(t.Context(), command.CreateQuotationCommand{
		TenantID: w.tid, CustomerLeadID: uuid.NewString(), CreatedByMembershipID: rep,
		Items: []command.QuotationLine{{ProductID: uuid.NewString(), Quantity: 1, DiscountBps: 1600}},
	})
	require.ErrorIs(t, err, quotation.ErrDiscountOverCap)

	w.policy = quotationtest.Policy{Set: func(p *commercepolicy.Policy) { p.Pricing.DiscountEnabled = false }}
	create = command.NewCreateQuotationHandler(fakeUoW{}, w.quotes, w.numbers, w.catalog, w.policy, quotationtest.SupplyStates{}, std30(), now, qID)
	_, err = create.Handle(t.Context(), command.CreateQuotationCommand{
		TenantID: w.tid, CustomerLeadID: uuid.NewString(), CreatedByMembershipID: rep,
		Items: []command.QuotationLine{{ProductID: uuid.NewString(), Quantity: 1, DiscountBps: 1}},
	})
	require.ErrorIs(t, err, quotation.ErrDiscountDisabled)
}

// TestQuotationLines_ATypedRate: a typed rate is taken only where the company allows it
// (pricing.rate_override) and the caller may type one; otherwise nothing is stored. A taken rate is
// the line's sale rate, its discount measured from the master's list rate, and that discount counts
// against the caller's limit like any other: a rep's typed 8% blocks their own conversion.
func TestQuotationLines_ATypedRate(t *testing.T) {
	t.Parallel()
	w := newWorld(t) // the fake catalogue lists every product at 9,000 (MRP 10,000)
	line := []command.QuotationLine{{ProductID: uuid.NewString(), Quantity: 2, RatePaise: 8280}}
	create := func(may bool) (quotation.ID, error) {
		return command.NewCreateQuotationHandler(fakeUoW{}, w.quotes, w.numbers, w.catalog, w.policy, quotationtest.SupplyStates{}, std30(), now, qID).Handle(t.Context(), command.CreateQuotationCommand{
			TenantID: w.tid, CustomerLeadID: uuid.NewString(), CreatedByMembershipID: rep, Items: line, MayOverrideRate: may,
		})
	}
	_, err := create(false)
	require.ErrorIs(t, err, quotation.ErrRateOverrideNotAllowed, "a caller without orders.quotations.override_rate")
	w.policy = quotationtest.Policy{Set: func(p *commercepolicy.Policy) { p.Pricing.RateOverride = false }}
	_, err = create(true)
	require.ErrorIs(t, err, quotation.ErrRateOverrideNotAllowed, "a company that prices from the master only")
	require.Empty(t, w.quotes.Store, "a refused typed rate stores nothing")

	w.policy = quotationtest.Policy{}
	id, err := create(true)
	require.NoError(t, err)
	q, _ := w.quotes.GetByID(t.Context(), w.tid, id)
	li := q.CurrentRevision().Items[0]
	require.Equal(t, int64(8280), li.UnitSalePaise)
	require.Equal(t, int64(9000), li.ListRatePaise)
	require.Equal(t, int32(800), li.DiscountBps, "720 off 9,000 is 8%")
	require.True(t, li.RateOverridden)
	require.ErrorIs(t, w.convert(id, rep, 50), quotation.ErrDiscountApprovalRequired, "the typed rate's 8% is above the rep's 5%")
}

// TestConversionGate is the walk of rule 4: a rep's 8% needs approval (their limit is 5%); a manager
// converting within their own limit is approval by acting; an approved request lets the rep
// convert; a revision supersedes it.
func TestConversionGate(t *testing.T) {
	t.Parallel()
	t.Run("within the rep's own limit converts", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		require.NoError(t, w.convert(w.quote(500), rep, 50))
	})
	t.Run("above it needs an approval", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		require.ErrorIs(t, w.convert(w.quote(800), rep, 50), quotation.ErrDiscountApprovalRequired)
	})
	t.Run("a manager converts within their own limit", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		require.NoError(t, w.convert(w.quote(800), manager, 20))
	})
	t.Run("an approved request lets the rep convert; a revision supersedes it", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		q := w.quote(800)
		reqID, err := w.askDiscount(q)
		require.NoError(t, err)
		_, err = w.askDiscount(q)
		require.ErrorIs(t, err, approval.ErrAlreadyPending, "one pending request per quotation")
		require.NoError(t, w.decide(reqID, caller(lead, 30, approval.KindDiscount), command.ActionApprove, ""))
		_, err = w.askDiscount(q)
		require.ErrorIs(t, err, approval.ErrAlreadyApproved)

		w.revise(q, 800)
		r, _ := w.approvals.GetByID(t.Context(), w.tid, reqID)
		require.Equal(t, approval.StateSuperseded, r.State())
		require.ErrorIs(t, w.convert(q, rep, 50), quotation.ErrDiscountApprovalRequired, "the approval was for the old revision")

		again, err := w.askDiscount(q)
		require.NoError(t, err)
		require.NoError(t, w.decide(again, caller(lead, 30, approval.KindDiscount), command.ActionApprove, ""))
		require.NoError(t, w.convert(q, rep, 50))
	})
	t.Run("nothing to ask within the rep's own limit", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		_, err := w.askDiscount(w.quote(300))
		require.ErrorIs(t, err, approval.ErrWithinLimit)
		_, err = w.askDiscount(w.quote(0))
		require.ErrorIs(t, err, approval.ErrWithinLimit, "a 0% quote is within the limit, not invalid")
	})
	t.Run("converting by acting supersedes the pending request (APR-I3)", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		q := w.quote(800)
		reqID, err := w.askDiscount(q)
		require.NoError(t, err)
		require.NoError(t, w.convert(q, manager, 20), "the manager's 12% covers 8%: approval by acting")
		r, _ := w.approvals.GetByID(t.Context(), w.tid, reqID)
		require.Equal(t, approval.StateSuperseded, r.State(), "nothing is left to decide once the order is made")
		require.ErrorIs(t, w.decide(reqID, caller(lead, 30, approval.KindDiscount), command.ActionApprove, ""), approval.ErrInvalidTransition)
	})
	t.Run("converting on an approval keeps it approved", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		q := w.quote(800)
		reqID, err := w.askDiscount(q)
		require.NoError(t, err)
		require.NoError(t, w.decide(reqID, caller(lead, 30, approval.KindDiscount), command.ActionApprove, ""))
		require.NoError(t, w.convert(q, rep, 50))
		r, _ := w.approvals.GetByID(t.Context(), w.tid, reqID)
		require.Equal(t, approval.StateApproved, r.State(), "the approval the conversion used stays on record")
	})
	t.Run("the company's rules as they are now re-apply (APR-M3)", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		q := w.quote(800)
		reqID, err := w.askDiscount(q)
		require.NoError(t, err)
		require.NoError(t, w.decide(reqID, caller(lead, 30, approval.KindDiscount), command.ActionApprove, ""))
		other := w.quote(900)

		w.policy = quotationtest.Policy{Set: func(p *commercepolicy.Policy) { p.Pricing.DiscountMaxBps = 700 }}
		require.ErrorIs(t, w.convert(q, rep, 50), quotation.ErrDiscountOverCap, "an approval granted under the old cap")
		require.ErrorIs(t, w.convert(other, manager, 20), quotation.ErrDiscountOverCap, "approval by acting under the old cap")
		_, err = w.askDiscount(other)
		require.ErrorIs(t, err, quotation.ErrDiscountOverCap, "a request nobody could decide is refused")

		w.policy = quotationtest.Policy{Set: func(p *commercepolicy.Policy) { p.Pricing.DiscountEnabled = false }}
		require.ErrorIs(t, w.convert(other, manager, 20), quotation.ErrDiscountDisabled)
	})
}

// TestDecideRule is the attack walk on the decide route: self-approval, a peer outside the chain,
// a senior without the permission, an outranked decider and a limit that does not cover the value.
func TestDecideRule(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		by   approval.Caller
		want error
	}{
		{name: "the rep themselves", by: caller(rep, 50, approval.KindDiscount), want: approval.ErrSelfDecision},
		{name: "a team lead of another team", by: caller(peerLead, 30, approval.KindDiscount), want: approval.ErrNotFound},
		{name: "their lead without the permission", by: caller(lead, 30), want: approval.ErrNotFound},
		{name: "their lead, whose 8% does not cover 10%", by: caller(lead, 30, approval.KindDiscount), want: approval.ErrOverDeciderLimit},
		{name: "an impersonation session", by: func() approval.Caller {
			c := caller(manager, 20, approval.KindDiscount)
			c.Impersonating = true
			return c
		}(), want: approval.ErrImpersonation},
		{name: "the manager above, whose 12% covers it", by: caller(manager, 20, approval.KindDiscount)},
		{name: "the administrator tier, whoever the rep reports to", by: caller(uuid.NewString(), 10, approval.KindDiscount)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			reqID, err := w.askDiscount(w.quote(1000))
			require.NoError(t, err)
			err = w.decide(reqID, tc.by, command.ActionApprove, "")
			if tc.want == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.want)
			r, _ := w.approvals.GetByID(t.Context(), w.tid, reqID)
			require.Equal(t, approval.StatePending, r.State(), "a refused decision changes nothing")
		})
	}
}

// TestImpersonation_MayNotAskOrPost (APR-M8): a support session may neither ask for a discount
// approval nor post a write-off, even within the default tier's limit; nothing is stored.
func TestImpersonation_MayNotAskOrPost(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.policy = quotationtest.Policy{Set: func(p *commercepolicy.Policy) {
		p.Approvals.WriteOffLimitPaise.Default = 100000 // a company that lets the default tier write off
	}}
	session := caller(uuid.NewString(), 10)
	session.Rank, session.Impersonating = nil, true
	q := w.quote(800)
	_, err := command.NewRequestDiscountApprovalHandler(fakeUoW{}, w.quotes, w.approvals, w.policy, now, func() approval.ID { return approval.ID(uuid.NewString()) }).
		Handle(t.Context(), command.RequestDiscountApprovalCommand{TenantID: w.tid, QuotationID: q, Requester: session, Reason: "matching the distributor's rate"})
	require.ErrorIs(t, err, approval.ErrImpersonation)
	_, err = w.writeOff(w.order(), 500, session)
	require.ErrorIs(t, err, approval.ErrImpersonation)
	require.Empty(t, w.approvals.Store)
	require.Empty(t, w.writeOffs.Rows)
}

func TestDecide_RejectNeedsAReasonAndWithdrawIsTheRequesters(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	reqID, err := w.askDiscount(w.quote(800))
	require.NoError(t, err)
	require.ErrorIs(t, w.decide(reqID, caller(lead, 30, approval.KindDiscount), command.ActionReject, ""), approval.ErrInvalid)
	require.ErrorIs(t, w.decide(reqID, caller(lead, 30, approval.KindDiscount), command.ActionWithdraw, ""), approval.ErrNotRequester)
	require.NoError(t, w.decide(reqID, caller(rep, 50), command.ActionWithdraw, ""))
	r, _ := w.approvals.GetByID(t.Context(), w.tid, reqID)
	require.Equal(t, approval.StateWithdrawn, r.State())
}

func (w *world) order() order.ID {
	w.t.Helper()
	q := w.quote(0)
	res, err := command.NewApproveQuotationHandler(fakeUoW{}, w.quotes, w.orders, w.approvals, w.numbers, w.policy, noSellers, now, oID).Handle(w.t.Context(), command.ApproveQuotationCommand{
		TenantID: w.tid, QuotationID: q, ApprovedByMembership: rep, ApproverRank: rankOf(50),
	})
	require.NoError(w.t, err)
	return res.OrderID
}

func (w *world) writeOff(oid order.ID, amount int64, by approval.Caller) (command.PostWriteOffResult, error) {
	return command.NewPostWriteOffHandler(fakeUoW{}, w.money, w.orders, w.writeOffs, w.approvals, w.balances, w.numbers, w.policy, now,
		func() writeoff.ID { return writeoff.ID(uuid.NewString()) }, func() approval.ID { return approval.ID(uuid.NewString()) }).
		Handle(w.t.Context(), command.PostWriteOffCommand{TenantID: w.tid, OrderID: oid, AmountPaise: amount, Reason: "short payment on delivery", PostedBy: by})
}

// TestWriteOffs: within the poster's limit it posts at once; above, a request goes up and posts in
// the approver's transaction; never above the outstanding balance.
func TestWriteOffs(t *testing.T) {
	t.Parallel()
	t.Run("a manager's ₹500 allowance posts at once", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		oid := w.order()
		res, err := w.writeOff(oid, 50000, caller(accManager, 20))
		require.NoError(t, err)
		require.True(t, res.Posted)
		require.EqualValues(t, 50000, w.writeOffs.TotalFor(oid.String()))
		require.Empty(t, w.approvals.Store)
	})
	t.Run("an executive's write-off goes up and posts on approval", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		oid := w.order()
		res, err := w.writeOff(oid, 4500, caller(accExec, 50))
		require.NoError(t, err)
		require.False(t, res.Posted)
		require.Zero(t, w.writeOffs.TotalFor(oid.String()), "nothing posts before the decision")
		_, err = w.writeOff(oid, 100, caller(accExec, 50))
		require.ErrorIs(t, err, approval.ErrAlreadyPending, "one pending write-off per invoice")

		require.NoError(t, w.decide(approval.ID(res.ID), caller(accManager, 20, approval.KindWriteOff), command.ActionApprove, ""))
		require.EqualValues(t, 4500, w.writeOffs.TotalFor(oid.String()))
		r, _ := w.approvals.GetByID(t.Context(), w.tid, approval.ID(res.ID))
		require.Equal(t, approval.StateApproved, r.State())
		require.Equal(t, w.writeOffs.Rows[0].ID().String(), r.WriteOffID())
		require.Equal(t, res.ID, w.writeOffs.Rows[0].ApprovalRequestID())
	})
	t.Run("the manager's limit must cover a request", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		oid := w.order()
		res, err := w.writeOff(oid, 60000, caller(accExec, 50))
		require.NoError(t, err)
		require.ErrorIs(t, w.decide(approval.ID(res.ID), caller(accManager, 20, approval.KindWriteOff), command.ActionApprove, ""), approval.ErrOverDeciderLimit)
	})
	t.Run("never above the outstanding balance", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		oid := w.order()
		_, err := w.writeOff(oid, 100001, caller(uuid.NewString(), 0))
		require.ErrorIs(t, err, writeoff.ErrExceedsOutstanding)
	})
	t.Run("an approval re-checks the balance at posting", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		oid := w.order()
		res, err := w.writeOff(oid, 4500, caller(accExec, 50))
		require.NoError(t, err)
		w.balances.Billed = 4000 // a payment came in meanwhile
		w2 := *w
		// the request outlived its reason: the approver's decision closes it (APR-M13)
		require.ErrorIs(t, w2.decide(approval.ID(res.ID), caller(accManager, 20, approval.KindWriteOff), command.ActionApprove, ""), command.ErrWriteOffOutlived)
		r, _ := w.approvals.GetByID(t.Context(), w.tid, approval.ID(res.ID))
		require.Equal(t, approval.StateSuperseded, r.State(), "it leaves every decide box")
		require.Zero(t, w.writeOffs.TotalFor(oid.String()), "nothing is written off")
	})
	t.Run("only a decider may close an outlived request", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		oid := w.order()
		res, err := w.writeOff(oid, 4500, caller(accExec, 50))
		require.NoError(t, err)
		w.balances.Billed = 4000
		w2 := *w
		require.ErrorIs(t, w2.decide(approval.ID(res.ID), caller(accManager, 20), command.ActionApprove, ""), approval.ErrNotFound, "no approving permission: not theirs to see")
		r, _ := w.approvals.GetByID(t.Context(), w.tid, approval.ID(res.ID))
		require.Equal(t, approval.StatePending, r.State())
	})
	t.Run("nothing is owed before the invoice", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		oid := w.order()
		w.balances.NoInvoice = true
		_, err := w.writeOff(oid, 100, caller(accManager, 20))
		require.ErrorIs(t, err, command.ErrInvoiceNotFound)
	})
	// Plan 2 T3 review I1: between the issue and orders.invoice_issued.v1's money step the order has an invoice and no
	// receivable yet; that is not "no invoice" but a balance still opening, a retryable 409 receivable_opening.
	t.Run("an invoiced order whose receivable is still opening", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		orders, tid, oid, actor, _ := packedOrder(t)
		require.NoError(t, orders.UpdateByID(t.Context(), tid, oid, func(o *order.Order) (bool, error) {
			return true, o.AttachInvoice(uuid.NewString(), actor, now())
		}))
		w.orders, w.tid = orders, tid
		w.balances.NoInvoice = true
		_, err := w.writeOff(oid, 100, caller(accManager, 20))
		require.ErrorIs(t, err, receivable.ErrOpening)
		require.NotErrorIs(t, err, command.ErrInvoiceNotFound)
	})
}

// fakeGateFacts answers every order with the same money and rule; the zero value holds no goods.
type fakeGateFacts struct{ facts query.GateFacts }

func (f *fakeGateFacts) DispatchMet(context.Context, tenancy.ID, *order.Order) (bool, error) {
	return f.facts.DispatchGate().Met, nil
}

func TestStartDispatch_TheCompanysGate(t *testing.T) {
	t.Parallel()
	owed := func(v int64) *int64 { return &v }
	full := commercepolicy.Payment{DispatchGate: commercepolicy.DispatchGateFullPay}
	fullWithCheques := commercepolicy.Payment{DispatchGate: commercepolicy.DispatchGateFullPay, ChequeInHandMeetsGate: true}
	advance := commercepolicy.Payment{DispatchGate: commercepolicy.DispatchGateAdvanceMet}
	for _, c := range []struct {
		name  string
		facts query.GateFacts
		met   bool
	}{
		{"full payment refuses one paisa owing", query.GateFacts{Payment: full, OutstandingPaise: owed(1)}, false},
		{"a cheque in hand meets the gate when allowed", query.GateFacts{Payment: fullWithCheques, OutstandingPaise: owed(1), ChequesInHandPaise: 1}, true},
		{"advance met passes a waived order", query.GateFacts{Payment: advance, AdvanceRequiredPaise: 500, Waived: true}, true},
		{"advance short", query.GateFacts{Payment: advance, AdvanceRequiredPaise: 500, AdvancePaidPaise: 499}, false},
		{"rule none never refuses", query.GateFacts{Payment: commercepolicy.Payment{DispatchGate: commercepolicy.DispatchGateNone}, OutstandingPaise: owed(900)}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newSagaWorld(t)
			w.gate.facts = c.facts
			o := w.order(order.StateInvoiced)
			cmd := w.cmd(o.ID())

			require.NoError(t, w.start().Handle(t.Context(), cmd))

			require.Len(t, w.enq.events, 1)
			if c.met {
				require.Equal(t, order.StateDispatching, w.state(o.ID()))
				require.IsType(t, integrationevents.OrderDispatchStartedV1{}, w.enq.events[0])
				return
			}
			require.Equal(t, order.StateInvoiced, w.state(o.ID()), "the order stays invoiced")
			require.Equal(t, dispatchrequest.ReasonPaymentGateNotMet, w.ledger(cmd.AttemptID).Reason())
			got, ok := w.enq.events[0].(integrationevents.OrderDispatchRefusedV1)
			require.True(t, ok, "got %T", w.enq.events[0])
			require.Equal(t, "payment_gate_not_met", got.Reason)
		})
	}
}
