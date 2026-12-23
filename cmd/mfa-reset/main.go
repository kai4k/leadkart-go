// Command mfa-reset resets ONE person's second factor from the server: the way back for a sole super user who
// lost the phone and the recovery codes, whom nobody can reset through the API (production lane B round 5;
// docs/runbooks/locked-out-super-user.md).
//
//	mfa-reset --email <sign-in email> --reason "<why, 10 to 500 characters>"
//
// It reads LEADKART_POSTGRES__DSN (the api's) and runs the staff reset's own code
// ([command.MfaServerResetHandler]): in one transaction the factor, its recovery codes and any pending
// replacement are revoked, the count of wrong codes and its lock end, every login rotates its stamp, every
// session ends, the person is told, and a common.audit_log_entry row with no actor
// (mfa_reset.factor_reset) carries the reason. It never touches a password, and prints no email or secret.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout, os.Getenv)
	stop()
	if err != nil {
		fmt.Fprintf(os.Stderr, "mfa-reset: %v\n", err)
		os.Exit(1)
	}
}

const usage = `usage: mfa-reset --email <sign-in email> --reason "<why, 10 to 500 characters>"`

func run(ctx context.Context, args []string, out io.Writer, getenv func(string) string) error {
	var who, reason string
	fs := flag.NewFlagSet("mfa-reset", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&who, "email", "", "the person's sign-in email")
	fs.StringVar(&reason, "reason", "", "why (10 to 500 characters)")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w\n%s", err, usage)
	}
	if fs.NArg() > 0 || who == "" {
		return errors.New(usage)
	}
	addr, err := email.New(who)
	if err != nil {
		return fmt.Errorf("--email: %w", err)
	}
	dsn := getenv("LEADKART_POSTGRES__DSN")
	if dsn == "" {
		return errors.New("LEADKART_POSTGRES__DSN required")
	}
	pool, err := pg.NewPool(ctx, dsn, pg.PoolConfig{})
	if err != nil {
		return fmt.Errorf("open db: %w", err)
	}
	defer pool.Close()

	tx := pg.NewTransactor(pool)
	memberships, persons, logins := adapters.NewMembershipRepository(pool, tx), adapters.NewPersonRepository(pool, tx), adapters.NewLoginRepository(pool, tx)
	newStamp := func() person.SecurityStamp { return person.NewSecurityStamp(ids.NewV7()) }
	guard := command.NewPersonChangeGuard(tx, adapters.NewAuthorityLockPG(), memberships, adapters.NewRoleRepository(pool, tx), persons, logins, newStamp, time.Now)
	reset := command.NewMfaResetHandler(guard, memberships, logins, adapters.NewRefreshTokenFamilyRepository(pool, tx),
		adapters.NewMfaRepositoryPG(pool, tx), adapters.NewMfaCodeCountsPG(pool, tx), adapters.NewOutboxEnqueuer(), time.Now, newStamp)
	done, err := command.NewMfaServerResetHandler(reset, persons, adapters.MfaServerResetAuditPG{}).
		Handle(ctx, command.MfaServerResetCommand{Email: addr, Reason: reason})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, `second factor reset
  person  %s (%s)
  factor  %s (revoked, with its recovery codes, any pending replacement and the count of wrong codes)
  logins  %d signed out (an open session ends within 30 seconds)
The password is unchanged. Whoever signs in with it next sets up the new authenticator: the person must do
that now, then change the password.
`, done.Name, done.PersonID, done.FactorID, done.Logins)
	return err
}
