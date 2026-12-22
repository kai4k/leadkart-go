//go:build integration

// SQL-CONTRACT COVERAGE (plan 2026-12-07, Plan 2 Task 3): the row lock the bulk import takes on the
// persons a chunk names. Read FOR KEY SHARE inside the import's unit of work, it keeps a person's
// address (an email change is a key update and waits for the import) without holding up any other
// person writer (FOR NO KEY UPDATE: a sign-in, a stamp rotation, an activation's credential issue),
// so an import never waits for, or deadlocks with, an activation of the same people elsewhere.
//
// arch-test:serial — the test holds real row locks.

package adapters_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

func TestGetManyByEmail_PersonWritersGoOnAndAnEmailChangeWaits(t *testing.T) {
	t.Parallel()
	r := newImportRig(t, repoFixture(t))
	ps := awaiting(t, 2)
	require.NoError(t, r.persons.AddMany(t.Context(), ps))
	moved, err := email.New("moved-" + ids.NewV7().String() + "@example.test")
	require.NoError(t, err)

	// write changes person id in a transaction of its own.
	write := func(id person.ID, change func(*person.Person) error) error {
		ctx, cancel := context.WithTimeout(t.Context(), lockHangGuard)
		defer cancel()
		return r.persons.UpdateByID(ctx, id, func(p *person.Person) (bool, error) { return true, change(p) })
	}
	changed := make(chan error, 1)
	changedDone := make(chan struct{})
	err = r.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		got, err := r.persons.GetManyByEmail(ctx, []email.Address{ps[0].Email(), ps[1].Email()})
		if err != nil || len(got) != 2 {
			return fmt.Errorf("read the chunk's persons: %d, %w", len(got), err)
		}
		// A person writer (the row lock every writer takes, then a non-key update) goes on.
		if err := write(ps[0].ID(), func(p *person.Person) error { return p.UpdateProfile(p.FirstName()+"x", p.LastName(), testNow) }); err != nil {
			return fmt.Errorf("a profile edit was held up by the import's lock: %w", err)
		}
		holder, _ := pg.TxFromContext(ctx)
		go func() {
			defer close(changedDone)
			changed <- write(ps[1].ID(), func(p *person.Person) error {
				return p.ChangeEmail(moved, person.EmailChange{By: person.ID(ids.NewV7().String())}, testNow)
			})
		}()
		if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%UPDATE identity.persons%", holder.Conn().PgConn().PID(), changedDone); err != nil {
			return fmt.Errorf("an email change must wait for the import that read the person: %w", err)
		}
		return nil
	})
	require.NoError(t, err)
	require.NoError(t, <-changed, "the email change goes through once the import ends")
}
