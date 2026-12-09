package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// revokeFamilies ends every active refresh family of the person but except (zero:
// none is kept). It runs in the caller's unit of work (ctx carries the transaction),
// AFTER the person row was locked and rewritten by persons.UpdateByID: the lock order
// is person row, then family rows, and nothing that holds a family lock takes a person
// lock, so two writers cannot wait on each other. Each family is reloaded under its own
// row lock inside UpdateByID, so a rotation that was in flight finishes first and is
// then revoked; a revoked family stays revoked.
//
// Used by the credential-replacing commands (change-password; an admin's password reset
// and email change, and an approved email-change request, ADR 0078), which keep none (the
// person signs in again with the new credential).
func revokeFamilies(ctx context.Context, families refreshtoken.Repository, personID person.ID, except refreshtoken.FamilyID, reason string, now time.Time) error {
	return revokeFamiliesWhere(ctx, families, personID, func(f *refreshtoken.Family) bool {
		return except.IsZero() || f.ID() != except
	}, reason, now)
}

// revokeTenantFamilies revokes the active refresh families of personID in tenantID only, with
// reason, in the caller's transaction (ADR 0079 amendment: a credential change in one company
// ends the sessions there; the person's sessions in other companies survive).
func revokeTenantFamilies(ctx context.Context, families refreshtoken.Repository, personID person.ID, tenantID tenant.ID, reason string, now time.Time) error {
	return revokeFamiliesWhere(ctx, families, personID, func(f *refreshtoken.Family) bool { return f.TenantID() == tenantID }, reason, now)
}

// revokeFamiliesWhere ends each active refresh family of the person that ends picks, with reason,
// in the caller's unit of work (see [revokeFamilies] for the lock order).
func revokeFamiliesWhere(ctx context.Context, families refreshtoken.Repository, personID person.ID, ends func(*refreshtoken.Family) bool, reason string, now time.Time) error {
	active, err := families.ListActiveForPerson(ctx, personID)
	if err != nil {
		return fmt.Errorf("list active families: %w", err)
	}
	for _, f := range active {
		if !ends(f) {
			continue
		}
		if err := families.UpdateByID(ctx, f.ID(), func(loaded *refreshtoken.Family) (bool, error) {
			if loaded.IsRevoked() {
				return false, nil
			}
			return true, loaded.Revoke(reason, now)
		}); err != nil {
			return fmt.Errorf("revoke family %s: %w", f.ID(), err)
		}
	}
	return nil
}
