//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-reason — writes rows the domain would refuse (a pending owner on an owned customer,
// a malformed key) to prove the CHECKs, and reads the partial indexes' definitions (their predicates are
// the contract under test), and reads pg_stat_activity (the race test waits for the
// database's own report that a statement waits on a row lock, never a sleep).

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ownedBy gives l to member, assigned by another member (a customer with an owner has no owner gap).
func ownedBy(t *testing.T, l *crmlead.CrmLead, member string) {
	t.Helper()
	require.NoError(t, l.Assign(member, uuid.NewString(), "manual", importedAt))
	l.PullEvents()
}

// waitingCustomer is an imported customer of tid (imported by member importer) waiting on keys.
func waitingCustomer(t *testing.T, tid tenant.ID, name, phone, importer string, keys crmlead.OwnerKeys) *crmlead.CrmLead {
	t.Helper()
	l := importedCustomer(t, tid, crmlead.Profile{ContactName: name, PhoneE164: phone, Pincode: "411001", AddressLine1: "Shop 1", StateCode: "27"},
		ids.NewV7().String(), importer, uuid.Nil)
	require.NoError(t, l.AwaitOwner(keys))
	return l
}

// A chunk lands customers waiting on an owner key (mobile, email or both) and one given to its owner at
// once; the keys round-trip, the partial indexes find the waiting ones by either key, and a claim assigns
// them in one statement, clears the keys, and writes the history in the same transaction. The owner gap
// drops out with the owner.
//
// SQL-contract: InsertCrmLeads (assignee, pending keys), ListCrmLeadIDsByPendingOwners,
// ListPendingOwnersOfCrmLeads, ListCrmLeadsForUpdate + UpdateCrmLeadOwners, InsertAssignmentHistories and
// the owner arm of ListCustomerCrmLeadsPage's missing filter.
func TestOwnerWaits_LandWaitAndClaim(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewCrmLeadRepository(pool, tx)
	history := adapters.NewAssignmentHistoryRepository(pool, tx)
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	importer, member := uuid.NewString(), uuid.NewString()

	byMobile := waitingCustomer(t, tid, "By Mobile", "+919876500101", importer, crmlead.OwnerKeys{Mobile: "+919829000101"})
	byEmail := waitingCustomer(t, tid, "By Email", "+919876500102", importer, crmlead.OwnerKeys{Email: "rep@owner.test"})
	both := waitingCustomer(t, tid, "Both", "+919876500103", importer, crmlead.OwnerKeys{Mobile: "+919829000103", Email: "other@owner.test"})
	owned := importedCustomer(t, tid, crmlead.Profile{ContactName: "Owned", PhoneE164: "+919876500104", Pincode: "411001", AddressLine1: "Shop 1", StateCode: "27"},
		ids.NewV7().String(), importer, uuid.Nil)
	claimed, err := owned.ClaimOwner(crmlead.OwnerKeys{}, member, ids.NewV7().String(), importedAt)
	require.NoError(t, err)
	require.False(t, claimed, "a customer waiting on nothing is claimed by nobody")
	ownedBy(t, owned, member)
	require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{byMobile, byEmail, both, owned}))

	got, err := repo.GetByID(ctx, tid, both.ID())
	require.NoError(t, err)
	require.Equal(t, crmlead.OwnerKeys{Mobile: "+919829000103", Email: "other@owner.test"}, got.PendingOwner())
	require.Empty(t, got.AssigneeMembershipID())
	got, err = repo.GetByID(ctx, tid, owned.ID())
	require.NoError(t, err)
	require.Equal(t, member, got.AssigneeMembershipID(), "the chunk stores the assignee its import matched")
	require.True(t, got.PendingOwner().IsZero())

	missingOwner := func() []string {
		t.Helper()
		page, err := repo.ListPage(ctx, tid, crmlead.ListFilter{Missing: crmlead.FieldOwner}, pagination.Cursor{}, 50)
		require.NoError(t, err)
		var names []string
		for _, l := range page.Items {
			names = append(names, l.Profile().ContactName)
		}
		return names
	}
	require.ElementsMatch(t, []string{"By Mobile", "By Email", "Both"}, missingOwner())

	keys := crmlead.OwnerKeySet{Mobiles: []string{"+919829000101", "+919829000103"}, Emails: []string{"rep@owner.test"}}
	waiting, err := repo.ListIDsByPendingOwners(ctx, tid, keys, 10)
	require.NoError(t, err)
	require.ElementsMatch(t, []crmlead.ID{byMobile.ID(), byEmail.ID(), both.ID()}, waiting)
	limited, err := repo.ListIDsByPendingOwners(ctx, tid, keys, 2)
	require.NoError(t, err)
	require.Len(t, limited, 2, "the batch is bounded")
	other, err := repo.ListIDsByPendingOwners(ctx, tenant.ID(ids.NewV7().String()), keys, 10)
	require.NoError(t, err)
	require.Empty(t, other, "another company's keys are its own")

	pending, err := repo.ListPendingOwners(ctx, tid, []crmlead.ID{byMobile.ID(), owned.ID()})
	require.NoError(t, err)
	require.Equal(t, map[crmlead.ID]crmlead.OwnerKeys{byMobile.ID(): {Mobile: "+919829000101"}}, pending)

	batch := ids.NewV7().String()
	var entries []*assignmenthistory.Entry
	err = tx.WithinTenantTx(ctx, tid.String(), func(ctx context.Context) error {
		if err := repo.UpdateByIDs(ctx, tid, []crmlead.ID{byMobile.ID(), byEmail.ID()}, func(l *crmlead.CrmLead) (bool, error) {
			ok, err := l.ClaimOwner(l.PendingOwner(), member, batch, importedAt)
			if err != nil || !ok {
				return ok, err
			}
			e, err := assignmenthistory.NewAs(assignmenthistory.ID(ids.NewV7().String()), tid, l.ID(), "", member, importer, "",
				crmlead.ReasonImportOwner, l.AssignedAt(), importedAt)
			if err != nil {
				return false, err
			}
			if e, err = e.InBatch(batch); err != nil {
				return false, err
			}
			entries = append(entries, e)
			return true, nil
		}); err != nil {
			return err
		}
		return history.AddMany(ctx, tid, entries)
	})
	require.NoError(t, err)

	for _, id := range []crmlead.ID{byMobile.ID(), byEmail.ID()} {
		got, err := repo.GetByID(ctx, tid, id)
		require.NoError(t, err)
		require.Equal(t, member, got.AssigneeMembershipID())
		require.True(t, got.PendingOwner().IsZero(), "the claim ends the wait")
		require.EqualValues(t, 1, got.AssignmentVersion())
		page, err := history.ListPageByLead(ctx, tid, id, pagination.Cursor{}, 10)
		require.NoError(t, err)
		require.Len(t, page.Items, 1)
		require.Equal(t, crmlead.ReasonImportOwner, page.Items[0].Reason())
		require.Equal(t, batch, page.Items[0].BatchID())
	}
	require.Equal(t, []string{"Both"}, missingOwner(), "an owner by any path ends the owner gap")
}

// A customer reassigned by hand while it waited stops waiting (the assignment clears its keys): a later
// member holding the key finds nothing to claim, and the hand assignment stands.
//
// SQL-contract: UpdateCrmLead writes the cleared keys; ListCrmLeadIDsByPendingOwners skips the lead.
func TestOwnerWaits_AHandAssignmentEndsTheWait(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	repo := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	importer, byHand := uuid.NewString(), uuid.NewString()
	l := waitingCustomer(t, tid, "Waiting", "+919876500111", importer, crmlead.OwnerKeys{Mobile: "+919829000111"})
	require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{l}))

	require.NoError(t, repo.UpdateByID(ctx, tid, l.ID(), func(l *crmlead.CrmLead) (bool, error) {
		return true, l.Assign(byHand, importer, "manual", importedAt)
	}))
	waiting, err := repo.ListIDsByPendingOwners(ctx, tid, crmlead.OwnerKeySet{Mobiles: []string{"+919829000111"}}, 10)
	require.NoError(t, err)
	require.Empty(t, waiting)
	got, err := repo.GetByID(ctx, tid, l.ID())
	require.NoError(t, err)
	require.Equal(t, byHand, got.AssigneeMembershipID())
	require.True(t, got.PendingOwner().IsZero())
}

// The schema holds the wait's rules whatever writes the row: a pending owner only on an unowned lead, a
// mobile in E.164 India form, an email in its stored (lower-case) form; each key has its partial index.
//
// SQL-contract: chk_crm_leads_pending_owner_unowned, _mobile, _email; idx_crm_leads_pending_owner_*.
func TestOwnerWaits_TheSchemaHoldsTheRules(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	repo := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	l := waitingCustomer(t, tid, "Waiting", "+919876500121", uuid.NewString(), crmlead.OwnerKeys{Mobile: "+919829000121"})
	require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{l}))

	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	for name, tc := range map[string]struct{ set, constraint string }{
		"owned":  {`assignee_membership_id = gen_random_uuid()`, "chk_crm_leads_pending_owner_unowned"},
		"mobile": {`pending_owner_mobile = '9829000121'`, "chk_crm_leads_pending_owner_mobile"},
		"email":  {`pending_owner_email = 'Rep@Owner.test'`, "chk_crm_leads_pending_owner_email"},
	} {
		// arch-test:serial — the cases share one row and each is refused, so none changes it.
		t.Run(name, func(t *testing.T) {
			_, err := owner.Exec(ctx, `UPDATE crm.crm_leads SET `+tc.set+` WHERE id = $1`, l.ID().String())
			var pgErr *pgconn.PgError
			require.ErrorAs(t, err, &pgErr)
			require.Equal(t, tc.constraint, pgErr.ConstraintName)
		})
	}
	for _, idx := range []string{"idx_crm_leads_pending_owner_mobile", "idx_crm_leads_pending_owner_email"} {
		var def string
		require.NoError(t, owner.QueryRow(ctx, `SELECT indexdef FROM pg_indexes WHERE schemaname = 'crm' AND indexname = $1`, idx).Scan(&def))
		require.Contains(t, def, "tenant_id")
		require.Contains(t, def, "IS NOT NULL")
	}
}

// oneOwner is the company's directory as the claim reads it: member holds key mobile. hold, when set, is
// closed once the claim has locked its customers and asks the directory, which then waits for release.
type oneOwner struct {
	mobile, member string
	hold, release  chan struct{}
}

func (o oneOwner) MembersByOwnerKeys(context.Context, tenant.ID, crmlead.OwnerKeySet) (command.OwnerMatches, error) {
	if o.hold != nil {
		close(o.hold)
		<-o.release
	}
	return command.OwnerMatches{ByMobile: map[string]string{o.mobile: o.member}, ByEmail: map[string]string{}}, nil
}

func (o oneOwner) OwnerKeysOf(context.Context, tenant.ID, []string) (map[string]crmlead.OwnerKeys, error) {
	return map[string]crmlead.OwnerKeys{o.member: {Mobile: o.mobile}}, nil
}

// waitForLockWait waits until a statement named statement (its sqlc name) waits on a row lock, as the
// database itself reports it, never a sleep.
func waitForLockWait(t *testing.T, pool *pgxpool.Pool, statement string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for { // arch-test:wait-justified polling the server's own wait state, bounded by the deadline
		var waiting int
		require.NoError(t, pool.QueryRow(t.Context(),
			`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%' || $1 || '%' AND pid <> pg_backend_pid()`,
			"name: "+statement).Scan(&waiting))
		if waiting > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never waited on the lock", statement)
		}
		time.Sleep(10 * time.Millisecond) // arch-test:wait-justified polling the server's own wait state, bounded by the deadline above
	}
}

// The hand assignment and the owner claim of one customer, in two transactions, in both orders (lane OW
// round 1, review M-7): whichever locks the customer first decides, the other waits for it and then acts on
// what it committed. A hand assignment first ends the wait, so the claim that waited writes nothing and
// records no history (through the handler, and through UpdateByIDs alone); a claim first gives the customer
// to its owner with its history, and the hand assignment that waited reassigns it from there.
//
// SQL-contract: ListPendingOwnersOfCrmLeads and ListCrmLeadsForUpdate (FOR UPDATE, re-checked after the
// wait) against GetCrmLeadByIDForUpdate.
func TestOwnerWaits_AHandAssignmentAndAClaimRace(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewCrmLeadRepository(pool, tx)
	history := adapters.NewAssignmentHistoryRepository(pool, tx)
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	importer, member, byHand := uuid.NewString(), uuid.NewString(), uuid.NewString()
	const key = "+919829000131"
	newClaim := func(dir command.OwnerDirectory) command.ClaimOwnersHandler {
		return command.NewClaimOwnersHandler(tx, repo, dir, history, func() time.Time { return importedAt },
			func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) }, uuid.New)
	}
	historyOf := func(id crmlead.ID) []*assignmenthistory.Entry {
		t.Helper()
		page, err := history.ListPageByLead(ctx, tid, id, pagination.Cursor{}, 10)
		require.NoError(t, err)
		return page.Items
	}
	waiting := func(phone string) *crmlead.CrmLead {
		t.Helper()
		l := waitingCustomer(t, tid, "Raced "+phone, phone, importer, crmlead.OwnerKeys{Mobile: key})
		require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{l}))
		return l
	}
	// byHandHolding assigns l by hand in its own transaction, holding the locked row until release.
	byHandHolding := func(l *crmlead.CrmLead) (holding, release chan struct{}, done chan error) {
		holding, release, done = make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			done <- repo.UpdateByID(ctx, tid, l.ID(), func(l *crmlead.CrmLead) (bool, error) {
				close(holding)
				<-release
				return true, l.Assign(byHand, importer, "manual", importedAt)
			})
		}()
		return holding, release, done
	}

	for name, claim := range map[string]func(l *crmlead.CrmLead) (int, error){
		"the handler": func(l *crmlead.CrmLead) (int, error) {
			out, err := newClaim(oneOwner{mobile: key, member: member}).ClaimWaiting(ctx, command.ClaimWaitingCommand{TenantID: tid, LeadIDs: []crmlead.ID{l.ID()}})
			return len(out.Claimed), err
		},
		"UpdateByIDs alone": func(l *crmlead.CrmLead) (int, error) {
			n := 0
			err := tx.WithinTenantTx(ctx, tid.String(), func(ctx context.Context) error {
				return repo.UpdateByIDs(ctx, tid, []crmlead.ID{l.ID()}, func(l *crmlead.CrmLead) (bool, error) {
					ok, err := l.ClaimOwner(l.PendingOwner(), member, ids.NewV7().String(), importedAt)
					if ok {
						n++
					}
					return ok, err
				})
			})
			return n, err
		},
	} {
		// arch-test:serial — the cases share the fixture's tenant; each has its own customer
		t.Run("a hand assignment first, then "+name, func(t *testing.T) {
			l := waiting(map[string]string{"the handler": "+919876500131", "UpdateByIDs alone": "+919876500132"}[name])
			holding, release, done := byHandHolding(l)
			<-holding
			claimed := make(chan error, 1)
			var n int
			go func() {
				var err error
				n, err = claim(l)
				claimed <- err
			}()
			waitForLockWait(t, pool, map[string]string{"the handler": "ListPendingOwnersOfCrmLeads", "UpdateByIDs alone": "ListCrmLeadsForUpdate"}[name])
			close(release)
			require.NoError(t, <-done)
			require.NoError(t, <-claimed)
			require.Zero(t, n, "the claim that waited gave nothing")
			got, err := repo.GetByID(ctx, tid, l.ID())
			require.NoError(t, err)
			require.Equal(t, byHand, got.AssigneeMembershipID())
			require.EqualValues(t, 1, got.AssignmentVersion(), "the claim wrote nothing")
			require.True(t, got.PendingOwner().IsZero())
			require.Empty(t, historyOf(l.ID()), "the claim recorded no history")
		})
	}

	// arch-test:serial — its own customer on the shared fixture
	t.Run("a claim first, then a hand assignment", func(t *testing.T) {
		l := waiting("+919876500133")
		hold, release := make(chan struct{}), make(chan struct{})
		claimed := make(chan error, 1)
		go func() {
			_, err := newClaim(oneOwner{mobile: key, member: member, hold: hold, release: release}).
				ClaimWaiting(ctx, command.ClaimWaitingCommand{TenantID: tid, LeadIDs: []crmlead.ID{l.ID()}})
			claimed <- err
		}()
		<-hold // the claim holds the customer locked
		assigned := make(chan error, 1)
		go func() {
			assigned <- repo.UpdateByID(ctx, tid, l.ID(), func(l *crmlead.CrmLead) (bool, error) {
				return true, l.Assign(byHand, importer, "manual", importedAt)
			})
		}()
		waitForLockWait(t, pool, "GetCrmLeadByIDForUpdate")
		close(release)
		require.NoError(t, <-claimed)
		require.NoError(t, <-assigned)
		got, err := repo.GetByID(ctx, tid, l.ID())
		require.NoError(t, err)
		require.Equal(t, byHand, got.AssigneeMembershipID(), "the hand assignment reassigns from the claim")
		require.EqualValues(t, 2, got.AssignmentVersion(), "the claim, then the hand")
		entries := historyOf(l.ID())
		require.Len(t, entries, 1, "the claim's history")
		require.Equal(t, crmlead.ReasonImportOwner, entries[0].Reason())
	})
}
