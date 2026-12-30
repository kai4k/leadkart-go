package command_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
)

func TestUpdatePersonProfileAndLiftGlobalSuspension_SaveTheLoadedPerson(t *testing.T) {
	t.Parallel()
	persons := persontest.NewFakeRepository()
	id := person.ID(awID(9601))
	p := personFor(t, persons, id)
	if err := p.GloballySuspend("fraud review", testNow); err != nil {
		t.Fatal(err)
	}

	update := command.NewUpdatePersonProfileHandler(persons, awClock)
	lift := command.NewLiftPersonGlobalSuspensionHandler(persons, awClock)
	if err := update.Handle(t.Context(), command.UpdatePersonProfileCommand{PersonID: id, FirstName: "Asha", LastName: "Rao"}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if err := lift.Handle(t.Context(), command.LiftPersonGlobalSuspensionCommand{PersonID: id}); err != nil {
		t.Fatalf("lift: %v", err)
	}
	got, err := persons.GetByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got.FirstName() != "Asha" || got.LastName() != "Rao" || got.IsGloballySuspended() {
		t.Fatalf("saved %q %q suspended=%v", got.FirstName(), got.LastName(), got.IsGloballySuspended())
	}

	nobody := person.ID(awID(9602))
	if err := update.Handle(t.Context(), command.UpdatePersonProfileCommand{PersonID: nobody, FirstName: "A"}); !errors.Is(err, command.ErrPersonNotFound) {
		t.Fatalf("update of nobody: %v", err)
	}
	if err := lift.Handle(t.Context(), command.LiftPersonGlobalSuspensionCommand{PersonID: nobody}); !errors.Is(err, command.ErrPersonNotFound) {
		t.Fatalf("lift of nobody: %v", err)
	}
}
