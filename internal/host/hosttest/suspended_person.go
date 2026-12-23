//go:build integration

package hosttest

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

func (f HTTPFixture) Suspend(t *testing.T, personID string) {
	t.Helper()
	if err := f.App.Commands.GlobalSuspendPerson.Handle(t.Context(), command.GlobalSuspendPersonCommand{
		PersonID: person.ID(personID), Reason: "http suspension",
	}); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	f.EvictStamp(t, personID)
}

func (f HTTPFixture) Lift(t *testing.T, personID string) {
	t.Helper()
	if err := f.App.Commands.LiftPersonGlobalSuspension.Handle(t.Context(), command.LiftPersonGlobalSuspensionCommand{PersonID: person.ID(personID)}); err != nil {
		t.Fatalf("lift: %v", err)
	}
}

func (f HTTPFixture) FamilyCount(t *testing.T, personID string) int {
	t.Helper()
	n, err := db.New(f.Pool).CountFamiliesForPerson(t.Context(), identitytest.UUID(t, personID))
	if err != nil {
		t.Fatalf("count families: %v", err)
	}
	return int(n)
}
