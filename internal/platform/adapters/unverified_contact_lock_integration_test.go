//go:build integration

// arch-test:no-synctest — the second writer blocks on a real Postgres row lock across the wire protocol, which a virtual
// clock cannot advance.
// arch-test:no-timeout-needed — every call uses t.Context() or a bounded context against the package's shared testcontainer;
// pgtest.RequireQueued bounds the one wait, and the holder is released.

package adapters_test

import (
	"context"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// Two edits of one contact do not run over each other: the second's load waits for the first's row lock (UpdateByID reads the
// contact FOR UPDATE), so it decides on what the first left. Without the lock the second compares and claims on a copy the first
// has already made stale (the review's race: two live contacts on one number).
func TestUnverifiedContactRepository_UpdateByIDLocksTheContactRow(t *testing.T) {
	t.Parallel()
	rig := newSupplyRig(t)
	m1, m2 := uniqueMobile(), uniqueMobile()
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	x := rig.created(t, "Xavier Pharma", m1)

	firstIn, release := make(chan struct{}), make(chan struct{})
	holder := make(chan uint32, 1)
	firstDone := make(chan error, 1)
	go func() { // E2: renames X, keeps M1, and holds its transaction open after the load
		firstDone <- command.NewEditUnverifiedContactHandler(rig.tx, pausingRepo{rig.contacts, firstIn, release, holder}, rig.mobiles, nowUTC).
			Handle(t.Context(), command.EditUnverifiedContactCommand{ContactID: x, Form: contactForm(t, "Xavier Renamed", m1), EditedBy: agent})
	}()
	<-firstIn
	secondRead := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() { // E1: moves X to M2
		secondDone <- command.NewEditUnverifiedContactHandler(rig.tx, readSignalRepo{rig.contacts, secondRead}, rig.mobiles, nowUTC).
			Handle(t.Context(), command.EditUnverifiedContactCommand{ContactID: x, Form: contactForm(t, "Xavier Pharma", m2), EditedBy: agent})
	}()
	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%platform.unverified_contacts%FOR UPDATE%", <-holder, secondRead); err != nil {
		close(release)
		t.Fatalf("the second edit must queue behind the first's row lock (the contact is read FOR UPDATE): %v", err)
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first edit: %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatalf("second edit: %v", err)
	}
	// the number the second edit left is free to take, and the one it moved to is held once
	z := rig.created(t, "Zed Pharma", m1)
	for mobile, want := range map[string]int{m1: 1, m2: 1} {
		gotScan, err := rig.reader.ListContacts(t.Context(), query.ContactSortOldest, query.ContactFilter{QMobile: mobile, NowAt: nowUTC()}, emptyCursor, 10)
		got := gotScan.Rows
		if err != nil || len(got) != want {
			t.Errorf("contacts holding %s = %d (%v), want %d (x=%s z=%s)", mobile, len(got), err, want, x, z)
		}
	}
}

// pausingRepo wraps the repository: the update callback signals that it loaded the row, then waits to be released.
type pausingRepo struct {
	unverifiedcontact.Repository
	loaded  chan struct{}
	release chan struct{}
	pid     chan<- uint32
}

func (p pausingRepo) UpdateByID(ctx context.Context, id unverifiedcontact.ID, fn func(*unverifiedcontact.UnverifiedContact) (bool, error)) error {
	return p.Repository.UpdateByID(ctx, id, func(c *unverifiedcontact.UnverifiedContact) (bool, error) {
		if tx, ok := pg.TxFromContext(ctx); ok {
			p.pid <- tx.Conn().PgConn().PID()
		}
		close(p.loaded)
		select {
		case <-p.release:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		return fn(c)
	})
}

// readSignalRepo wraps the repository: the callback signals that the row was read (a writer that got past the lock).
type readSignalRepo struct {
	unverifiedcontact.Repository
	read chan struct{}
}

func (p readSignalRepo) UpdateByID(ctx context.Context, id unverifiedcontact.ID, fn func(*unverifiedcontact.UnverifiedContact) (bool, error)) error {
	return p.Repository.UpdateByID(ctx, id, func(c *unverifiedcontact.UnverifiedContact) (bool, error) {
		close(p.read)
		return fn(c)
	})
}
