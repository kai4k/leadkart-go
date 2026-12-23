//go:build integration

package command_test

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
)

// The one place the integration rig builds the two password handlers.
func newChangePasswordHandler(pool *pgxpool.Pool, persons *adapters.PersonRepository, logins *adapters.LoginRepository, families *adapters.RefreshTokenFamilyRepository, tx *pg.Transactor, now func() time.Time) command.ChangePasswordHandler {
	return command.NewChangePasswordHandler(persons, logins, families, adapters.NewTenantRepository(pool, tx), tx, passwordpolicy.Noop{}, unlimitedAttempts{}, now, testNewStamp)
}
