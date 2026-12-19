//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; every call is a short transaction.
// arch-test:sql-contract — deposit slips, their cheques and the one-open-slip rule on real Postgres under RLS.
// arch-test:raw-sql-justified — seeds 100,000 slips in one statement as the schema owner (FK triggers off: the plan, not the
// slip graph, is under test) and plans the SHIPPED list statement.

package adapters_test

import (
	"context"
	"crypto/md5"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
)

type fixedBank struct{ id string }

func (f fixedBank) BankAccount(_ context.Context, _ tenant.ID, id string) (command.BankAccountInfo, error) {
	if id != f.id {
		return command.BankAccountInfo{}, command.ErrBankAccountNotFound
	}
	return command.BankAccountInfo{Label: "HDFC current, HDFC Bank, ****5678", Active: true}, nil
}

// A slip is made, changed while draft, deposited with its cheques and cleared but one, all in single
// transactions; a cheque is on one open slip; a slip with a cheque that cannot be deposited changes nothing.
func TestDepositSlip_LifecycleAndTheOneOpenSlipRule(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	cheques := adapters.NewChequeRepository(pool, tx)
	slips := adapters.NewDepositSlipRepository(pool, tx)
	policy := adapters.NewPolicyReplicaRepository(pool, tx)
	payments := adapters.NewPaymentRepository(pool, tx)
	orders := adapters.NewOrderRepository(pool, tx)
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	today := expiry.BusinessDay(time.Now(), 330)
	bank := uuid.NewString()

	record := command.NewRecordChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, orders, policy, time.Now, func() cheque.ID { return cheque.ID(uuid.NewString()) })
	mk := func(number string, date time.Time) cheque.ID {
		id, err := record.Handle(ctx, command.RecordChequeCommand{
			TenantID: tid, CustomerLeadID: uuid.NewString(), Number: number, DraweeBank: "SBI", DrawerName: "Gupta Pharma", AmountPaise: 100000, ChequeDate: date, By: actor,
		})
		require.NoError(t, err)
		return id
	}
	a, b, future := mk("300001", today), mk("300002", today), mk("300003", today.AddDate(0, 0, 20))

	create := command.NewCreateDepositSlipHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), slips, cheques, fixedBank{id: bank}, adapters.NewDocumentNumberAllocator(pool), time.Now, func() depositslip.ID { return depositslip.ID(uuid.NewString()) })
	deposit := command.NewDepositSlipHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), slips, cheques, policy, time.Now)
	clear := command.NewClearDepositSlipHandler(tx, slips, command.NewClearChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, payments, adapters.NewOutboxEnqueuer(), policy, time.Now, func() payment.ID { return payment.ID(uuid.NewString()) }))

	id, err := create.Handle(ctx, command.CreateDepositSlipCommand{TenantID: tid, BankAccountID: bank, ChequeIDs: []string{a.String(), b.String()}, By: actor})
	require.NoError(t, err)
	got, err := slips.GetByID(ctx, tid, id)
	require.NoError(t, err)
	require.Len(t, got.Lines(), 2)
	require.EqualValues(t, 200000, got.TotalPaise())
	require.Equal(t, fmt.Sprintf("DS-%04d", got.NumberSeq()), documentnumber.Format(documentnumber.KindDepositSlip, got.NumberSeq()))

	_, err = create.Handle(ctx, command.CreateDepositSlipCommand{TenantID: tid, BankAccountID: bank, ChequeIDs: []string{b.String()}, By: actor})
	require.ErrorIs(t, err, depositslip.ErrChequeOnOpenSlip, "the partial unique index keeps a cheque on one open slip")
	// a cheque on the draft is not deposited on its own (RCV-I6): the refusal names the slip
	alone := command.NewDepositChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, slips, policy, time.Now).Handle(ctx, command.ChequeDayCommand{TenantID: tid, ChequeID: b})
	var onSlip *command.ChequeOnOpenSlipError
	require.ErrorAs(t, alone, &onSlip)
	require.Equal(t, documentnumber.Format(documentnumber.KindDepositSlip, got.NumberSeq()), onSlip.SlipNumber)
	_, onAny, err := slips.OpenSlipOf(ctx, tid, future)
	require.NoError(t, err)
	require.False(t, onAny, "a cheque on no slip")
	_, err = create.Handle(ctx, command.CreateDepositSlipCommand{TenantID: tid, BankAccountID: uuid.NewString(), ChequeIDs: []string{b.String()}, By: actor})
	require.ErrorIs(t, err, command.ErrBankAccountNotFound)

	// another company never sees it
	_, err = slips.GetByID(tenancy.WithID(t.Context(), tenancy.ID(other.String())), other, id)
	require.ErrorIs(t, err, depositslip.ErrNotFound)

	require.NoError(t, deposit.Handle(ctx, command.DepositSlipCommand{TenantID: tid, SlipID: id}))
	for _, c := range []cheque.ID{a, b} {
		ch, gerr := cheques.GetByID(ctx, tid, c)
		require.NoError(t, gerr)
		require.Equal(t, cheque.StateDeposited, ch.State())
	}
	// once deposited, the cheques leave the open set: the same cheque can sit on a new slip after a bounce
	require.NoError(t, clear.Handle(ctx, command.ClearDepositSlipCommand{TenantID: tid, SlipID: id, ExceptChequeIDs: []string{b.String()}, By: actor}))
	ca, _ := cheques.GetByID(ctx, tid, a)
	cb, _ := cheques.GetByID(ctx, tid, b)
	require.Equal(t, cheque.StateCleared, ca.State())
	require.Equal(t, cheque.StateDeposited, cb.State())

	// a slip holding a cheque that cannot be deposited yet refuses as a whole, and changes nothing
	c2, err := record.Handle(ctx, command.RecordChequeCommand{TenantID: tid, CustomerLeadID: uuid.NewString(), Number: "300004", DraweeBank: "SBI", DrawerName: "X", AmountPaise: 5000, ChequeDate: today, By: actor})
	require.NoError(t, err)
	mixed, err := create.Handle(ctx, command.CreateDepositSlipCommand{TenantID: tid, BankAccountID: bank, ChequeIDs: []string{c2.String(), future.String()}, By: actor})
	require.NoError(t, err)
	require.ErrorIs(t, deposit.Handle(ctx, command.DepositSlipCommand{TenantID: tid, SlipID: mixed}), cheque.ErrNotDue)
	c2got, _ := cheques.GetByID(ctx, tid, c2)
	require.Equal(t, cheque.StateInHand, c2got.State(), "the cheque that could be deposited was not: the slip is one transaction")
	still, _ := slips.GetByID(ctx, tid, mixed)
	require.Equal(t, depositslip.StateDraft, still.State())

	// the list: newest first, with count and total, keyset
	page, err := slips.ListPage(ctx, tid, query.DepositSlipFilter{}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, page, 2)
	require.Equal(t, mixed.String(), page[0].ID)
	require.Equal(t, 2, page[0].ChequeCount)
	require.EqualValues(t, 105000, page[0].TotalPaise)
	cheq, err := slips.Cheques(ctx, tid, mixed)
	require.NoError(t, err)
	require.Len(t, cheq, 2)
}

// seedSlipLists seeds 5 companies of 20,000 slips each and analyses them; account is the SQL giving a slip's
// bank account id. It returns one of the five.
func seedSlipLists(t *testing.T, account string) uuid.UUID {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one deposit slip.
	// The gate owns the statistics of both tables the statement reads: the slips and their cheques (three a slip),
	// counted per slip by key. It once seeded no cheque and passed only while orders.deposit_slip_cheques had never
	// been analysed (the 10-page default made the key probe cheapest); analysed empty, a Seq Scan of no pages won.
	tail := pgtest.Tail{Seed: "ds", From: 5, To: 5004, Each: 1, Like: pgtest.Company("ds", 0)}
	cheques := pgtest.Tail{Seed: "ds", From: 5, To: 5004, Each: 3, Like: pgtest.Company("ds", 0)}
	seeded := "tenant_id IN (SELECT md5('ds' || g)::uuid FROM generate_series(0, 4) g)"
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.deposit_slip_cheques", Where: seeded}, cheques.Rows("orders.deposit_slip_cheques"),
		pgtest.Rows{Table: "orders.deposit_slips", Where: seeded}, tail.Rows("orders.deposit_slips"))
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.deposit_slips (id, tenant_id, number_seq, bank_account_id, bank_label, state, deposit_on, created_by_membership_id, created_at, updated_at)
		SELECT md5('ds-s' || g)::uuid, md5('ds' || (g % 5))::uuid, g, `+account+`, 'HDFC', 'draft', NULL, gen_random_uuid(), now() - (g || ' minutes')::interval, now()
		FROM generate_series(1, 100000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.deposit_slip_cheques (tenant_id, slip_id, cheque_id, amount_paise, draft, created_by_membership_id)
		SELECT md5('ds' || (g % 5))::uuid, md5('ds-s' || g)::uuid, md5('ds-c' || g || '-' || k)::uuid, 35000, true, gen_random_uuid()
		FROM generate_series(1, 100000) g CROSS JOIN generate_series(1, 3) k`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "orders.deposit_slips")           // and analysed
	pgtest.SeedTail(t, owner, cheques, "orders.deposit_slip_cheques") // and analysed
	var tid uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('ds1')::uuid`).Scan(&tid))
	return tid
}

// The slip list walks idx_orders_deposit_slips_list in order with no sort and a primary-key probe per
// row for its count, under a custom and a generic plan, with realistic statistics (5 companies, 20,000 slips each).
func TestDepositSlipList_UsesItsIndexUnderCustomAndGenericPlans(t *testing.T) {
	// every slip its own account
	tid := seedSlipLists(t, "gen_random_uuid()")

	st := pgtest.ShippedStatement(t, "sql/deposit_slips.sql", "ListDepositSlipsPage")
	args := st.Args(t, nil, map[string]any{
		"tenant_id": tid.String(), "has_cursor": true, "cursor_created_at": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), "cursor_id": uuid.NewString(), "row_limit": 51,
	})
	requireSlipWalk(t, "unfiltered", tid, st, true, args)
}

// The filtered slip page (ADR 0089) walks the same index, every filter only thinning the walk, for a company
// that banks with three accounts. The reader plans it custom.
func TestDepositSlipList_FiltersWalkItsIndex(t *testing.T) {
	tid := seedSlipLists(t, "md5('ds-a' || (g % 5) || '-' || (g / 5 % 3))::uuid")
	st := pgtest.ShippedStatement(t, "sql/deposit_slips.sql", "ListDepositSlipsFilteredPage")
	var account uuid.UUID
	sum := md5.Sum([]byte("ds-a1-0"))
	copy(account[:], sum[:])
	for shape, filter := range map[string]struct {
		name  string
		value any
	}{
		"state":      {"states", []string{"draft"}},
		"account":    {"bank_account_ids", []string{account.String()}},
		"made after": {"created_from", time.Now().Add(-1000 * time.Hour).UTC().Format(time.RFC3339)},
	} {
		requireSlipWalk(t, shape, tid, st, false, st.Args(t, nil, map[string]any{
			"tenant_id": tid.String(), "has_cursor": false, "cursor_created_at": nil, "cursor_id": nil, "row_limit": 51, filter.name: filter.value,
		}))
	}
}

// requireSlipWalk fails unless the custom plan of the page, and the generic one when asked, read the list index
// in order.
func requireSlipWalk(t *testing.T, shape string, tid uuid.UUID, st pgtest.Statement, generic bool, args []any) {
	t.Helper()
	ctx := t.Context()
	plans := map[string]func(pgx.Tx) (string, error){
		"custom": func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
	}
	if generic {
		plans["generic"] = func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) }
	}
	for mode, plan := range plans {
		dbtx, err := ordersPool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, dbtx, tid.String())
		got, err := plan(dbtx)
		require.NoError(t, dbtx.Rollback(ctx))
		require.NoError(t, err)
		require.Contains(t, pgtest.IndexNames(got), "idx_orders_deposit_slips_list", "%s %s plan reads another index:\n%s", shape, mode, got)
		require.NotContains(t, got, `"Node Type": "Sort"`, "%s %s plan sorts instead of walking the index in order:\n%s", shape, mode, got)
		require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s %s plan scans a table:\n%s", shape, mode, got)
	}
}
