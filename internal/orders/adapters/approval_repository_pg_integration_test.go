//go:build integration

// arch-test:no-timeout-needed — per-test clone database; each case is a few short tenant-scoped txs.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
)

func discountRequest(t *testing.T, tid tenancy.ID, quotationID string, requester memberid.ID, rank int, bps int64, at time.Time) *approval.Request {
	t.Helper()
	a, err := approval.New(approval.NewInput{
		ID: approval.ID(uuid.NewString()), TenantID: tid, Kind: approval.KindDiscount,
		Subject:        approval.Subject{QuotationID: quotationID, RevisionNumber: 1, Ref: "QT-0001", CustomerLeadID: uuid.NewString()},
		RequestedValue: bps, LimitAtRequest: 100, Requester: requester, RequesterRank: rank,
		Reason: "regular customer, large order", Now: at,
	})
	require.NoError(t, err)
	return a
}

func senior() approval.Decider {
	rank := 1
	return approval.Decider{MembershipID: memberid.ID(uuid.NewString()), Rank: &rank, Above: true, Permitted: true, LimitCovers: true}
}

func reject(t *testing.T, repo *adapters.ApprovalRepository, tid tenancy.ID, id approval.ID, d approval.Decider) {
	t.Helper()
	require.NoError(t, repo.UpdateByID(t.Context(), tid, id, func(a *approval.Request) (bool, error) {
		return true, a.Reject(d, "price too low", nowUTC())
	}))
}

// TestApprovalRepository_OnePendingRequestPerSubject: the partial unique indexes answer
// ErrAlreadyPending for a second pending request on a quotation or an invoice; a decided one frees it.
//
// SQL-contract: partial unique indexes on pending requests
func TestApprovalRepository_OnePendingRequestPerSubject(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewApprovalRepository(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	asker := memberid.ID(uuid.NewString())

	quotationID := seedQuotationAt(t, adapters.NewQuotationRepository(pool, tx), tid, uuid.NewString(), nowUTC()).ID().String()
	invID := seedInvoiceGraph(t, tx, tid, asker)
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(t.Context(), tid, invID)
	require.NoError(t, err)
	writeOff := func() *approval.Request {
		a, err := approval.New(approval.NewInput{
			ID: approval.ID(uuid.NewString()), TenantID: tid, Kind: approval.KindWriteOff,
			Subject:        approval.Subject{OrderID: inv.OrderID().String(), InvoiceID: invID.String(), Ref: "SO-0001", CustomerLeadID: uuid.NewString()},
			RequestedValue: 500, LimitAtRequest: 0, Requester: asker, RequesterRank: 5,
			Reason: "customer will never pay this", Now: nowUTC(),
		})
		require.NoError(t, err)
		return a
	}

	for name, ask := range map[string]func() *approval.Request{
		"quotation": func() *approval.Request { return discountRequest(t, tid, quotationID, asker, 5, 500, nowUTC()) },
		"invoice":   writeOff,
	} {
		first := ask()
		require.NoError(t, repo.Add(t.Context(), first), name)
		require.ErrorIs(t, repo.Add(t.Context(), ask()), approval.ErrAlreadyPending, name)
		reject(t, repo, tid, first.ID(), senior())
		require.NoError(t, repo.Add(t.Context(), ask()), "%s: a decided request frees the subject", name)
	}
}

// TestApprovalRepository_RoundTripsAndIsTenantOwned: a decision is saved, a refused mutation is not,
// and another company neither reads, lists nor changes the request.
//
// SQL-contract: column round trip, rollback and tenant RLS
func TestApprovalRepository_RoundTripsAndIsTenantOwned(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewApprovalRepository(pool, tx)
	tid, other := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	quotationID := seedQuotationAt(t, adapters.NewQuotationRepository(pool, tx), tid, uuid.NewString(), nowUTC()).ID().String()
	a := discountRequest(t, tid, quotationID, memberid.ID(uuid.NewString()), 5, 500, nowUTC())
	require.NoError(t, repo.Add(t.Context(), a))

	got, err := repo.GetByID(t.Context(), tid, a.ID())
	require.NoError(t, err)
	require.Equal(t, a.Subject(), got.Subject())
	require.Equal(t, a.Requester(), got.Requester())
	require.EqualValues(t, 500, got.RequestedValue())
	require.Equal(t, approval.StatePending, got.State())

	open, err := repo.ListOpenByQuotation(t.Context(), tid, quotationID)
	require.NoError(t, err)
	require.Equal(t, []approval.ID{a.ID()}, open)

	_, err = repo.GetByID(t.Context(), tid, approval.ID(uuid.NewString()))
	require.ErrorIs(t, err, approval.ErrNotFound)
	_, err = repo.GetByID(t.Context(), other, a.ID())
	require.ErrorIs(t, err, approval.ErrNotFound)
	require.ErrorIs(t, repo.UpdateByID(t.Context(), other, a.ID(), func(*approval.Request) (bool, error) {
		t.Fatal("another company's request reached the mutator")
		return false, nil
	}), approval.ErrNotFound)
	foreign, err := repo.ListByFilter(t.Context(), other, approval.ListFilter{Kind: approval.KindDiscount, Caller: memberid.ID(uuid.NewString()), Limit: 10})
	require.NoError(t, err)
	require.Empty(t, foreign)

	decider := senior()
	require.ErrorIs(t, repo.UpdateByID(t.Context(), tid, a.ID(), func(r *approval.Request) (bool, error) {
		require.NoError(t, r.Reject(decider, "discarded", nowUTC()))
		return false, approval.ErrNotAbove
	}), approval.ErrNotAbove)
	got, err = repo.GetByID(t.Context(), tid, a.ID())
	require.NoError(t, err)
	require.Equal(t, approval.StatePending, got.State(), "a refused mutation saves nothing")

	reject(t, repo, tid, a.ID(), decider)
	got, err = repo.GetByID(t.Context(), tid, a.ID())
	require.NoError(t, err)
	require.Equal(t, approval.StateRejected, got.State())
	require.Equal(t, "price too low", got.DecisionReason())
	require.Equal(t, decider.MembershipID, *got.DecidedBy())
	require.True(t, nowUTC().Equal(*got.DecidedAt()))

	latest, err := repo.GetLatestForRevision(t.Context(), tid, quotationID, 1)
	require.NoError(t, err)
	require.Equal(t, a.ID(), latest.ID())
	approved, err := repo.ExistsApprovedForRevision(t.Context(), tid, quotationID, 1)
	require.NoError(t, err)
	require.False(t, approved, "a rejected request approves nothing")
}

// TestApprovalRepository_ListByFilter: the decide box holds only juniors' requests the caller may
// decide (never their own), inside the requester and value bounds; Mine holds only one's own; both
// page by keyset in either direction.
//
// SQL-contract: decide-box predicates and keyset paging in SQL
func TestApprovalRepository_ListByFilter(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewApprovalRepository(pool, tx)
	quotations := adapters.NewQuotationRepository(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	boss, ravi, meena := memberid.ID(uuid.NewString()), memberid.ID(uuid.NewString()), memberid.ID(uuid.NewString())

	add := func(n int, by memberid.ID, rank int, bps int64) approval.ID {
		at := nowUTC().Add(time.Duration(n) * time.Minute)
		q := seedQuotationAt(t, quotations, tid, uuid.NewString(), at)
		a := discountRequest(t, tid, q.ID().String(), by, rank, bps, at)
		require.NoError(t, repo.Add(t.Context(), a))
		return a.ID()
	}
	r1 := add(1, ravi, 5, 500)
	m2 := add(2, meena, 5, 900)
	own := add(3, boss, 3, 500)
	peer := add(4, memberid.ID(uuid.NewString()), 3, 500)
	r5 := add(5, ravi, 5, 500)

	list := func(f approval.ListFilter) []approval.ID {
		t.Helper()
		rows, err := repo.ListByFilter(t.Context(), tid, f)
		require.NoError(t, err)
		ids := []approval.ID{}
		for _, r := range rows {
			ids = append(ids, r.ID())
		}
		return ids
	}
	box := approval.ListFilter{Kind: approval.KindDiscount, Caller: boss, CallerRank: 3, Limit: 10}
	require.Equal(t, []approval.ID{r5, m2, r1}, list(box), "own and same-rank requests are not offered")
	require.NotContains(t, list(box), own)
	require.NotContains(t, list(box), peer)

	bounded, limit := box, int64(500)
	bounded.Requesters = []memberid.ID{ravi}
	require.Equal(t, []approval.ID{r5, r1}, list(bounded))
	bounded.Requesters = []memberid.ID{}
	require.Empty(t, list(bounded), "an empty subtree sees nothing")
	bounded.Requesters, bounded.MaxValue = nil, &limit
	require.Equal(t, []approval.ID{r5, r1}, list(bounded), "above the caller's limit is not offered")

	oldest := box
	oldest.OldestFirst, oldest.Limit = true, 2
	require.Equal(t, []approval.ID{r1, m2}, list(oldest))

	mine := approval.ListFilter{Mine: true, Caller: ravi, Limit: 10}
	require.Equal(t, []approval.ID{r5, r1}, list(mine))

	for name, f := range map[string]approval.ListFilter{"box": box, "mine": mine} {
		for _, ascending := range []bool{false, true} {
			f.Ascending, f.Limit, f.CursorID = ascending, 10, ""
			all := list(f)
			f.Limit = 1
			var walked []approval.ID
			for range len(all) + 1 {
				rows, err := repo.ListByFilter(t.Context(), tid, f)
				require.NoError(t, err)
				if len(rows) == 0 {
					break
				}
				walked = append(walked, rows[0].ID())
				f.CursorID, f.CursorCreatedAt = rows[0].ID(), rows[0].CreatedAt()
			}
			require.Equal(t, all, walked, "%s ascending=%t", name, ascending)
			if ascending {
				require.Equal(t, r1, all[0], name)
			}
		}
	}
}
