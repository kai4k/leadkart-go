package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// sessionEnder runs a sign-out (logout, revoking one device, signing out everywhere)
// as one transaction that first ends the person's current sessions the sign-out covers
// (one per company), then revokes the refresh families (review PSR-M3). Ending the session
// evicts the cached session guard after the commit, so the signed-out device's access
// token is refused (401 session_replaced) on its very next request instead of living
// out its ten minutes. Lock order person row → family rows, as the sign-in and the
// credential changes take them, so a sign-out and a sign-in of one person serialise
// instead of deadlocking.
type sessionEnder struct {
	persons person.Repository
	uow     pg.UnitOfWork
}

func newSessionEnder(persons person.Repository, uow pg.UnitOfWork, who string) sessionEnder {
	if persons == nil {
		panic(fmt.Errorf("command: %s persons repository required", who))
	}
	if uow == nil {
		panic(fmt.Errorf("command: %s unit of work required", who))
	}
	return sessionEnder{persons: persons, uow: uow}
}

// signOut ends each current session of the person (one per company) that ends picks and then
// runs revoke, in one transaction. A person who is gone changes nothing on the person side; the
// families are still revoked.
func (s sessionEnder) signOut(ctx context.Context, id person.ID, now time.Time, ends func(current person.SessionID) bool, revoke func(ctx context.Context) error) error {
	return s.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		err := s.persons.UpdateByID(ctx, id, func(p *person.Person) (bool, error) {
			changed := false
			for _, current := range p.Sessions() {
				if ends(current) && p.EndSession(current, now) {
					changed = true
				}
			}
			return changed, nil
		})
		if err != nil && !errors.Is(err, person.ErrNotFound) {
			return fmt.Errorf("end the current session: %w", err)
		}
		return revoke(ctx)
	})
}
