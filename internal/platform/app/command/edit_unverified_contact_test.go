package command_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

// failingUpdate answers every update with err, as a transaction the database rolled back does.
type failingUpdate struct {
	unverifiedcontact.Repository
	err error
}

func (f failingUpdate) UpdateByID(context.Context, unverifiedcontact.ID, func(*unverifiedcontact.UnverifiedContact) (bool, error)) error {
	return f.err
}

// A deadlock the database broke (40P01) in an edit is a retryable write conflict, not an unnamed failure; any other database
// error stays one.
func TestEdit_ADeadlockIsAWriteConflict(t *testing.T) {
	t.Parallel()
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	edit := func(cause error) error {
		return command.NewEditUnverifiedContactHandler(platformtest.NewFakeUnitOfWork(contacts), failingUpdate{contacts, cause}, platformtest.NewFakeMobileRegistry(contacts), func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) }).
			Handle(t.Context(), command.EditUnverifiedContactCommand{ContactID: unverifiedcontact.ID(ids.NewV7().String()), Form: leadform.Form{}, EditedBy: unverifiedcontact.MembershipID(ids.NewV7().String())})
	}
	deadlock := fmt.Errorf("update: %w", &pgconn.PgError{Code: pg.SQLStateDeadlockDetected})
	if err := edit(deadlock); !errors.Is(err, command.ErrWriteConflict) || !errors.Is(err, deadlock) {
		t.Errorf("a deadlock = %v, want ErrWriteConflict keeping its cause", err)
	}
	if err := edit(&pgconn.PgError{Code: "23505"}); errors.Is(err, command.ErrWriteConflict) {
		t.Errorf("a unique violation = %v, want it left as it is", err)
	}
}
