// Command mfa-keys reports and moves what the MFA keyring seals (review sec1 I2).
//
//	mfa-keys status                   per key id: unrevoked factors and live recovery codes
//	mfa-keys reseal --reason "<why>"  re-seal every unrevoked factor under the front key
//
// It reads LEADKART_POSTGRES__DSN and LEADKART_IDENTITY__MFA_KEYS (the keyring, front key first; every
// key still sealing a factor must be listed). Each factor moves in its own transaction, under its row
// lock, with a common.audit_log_entry row (mfa_keys.factor_resealed): an old key may leave the keyring
// once status shows it seals no factor and answers for no recovery code (the codes are replaced by the
// person, never re-keyed).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Getenv); err != nil {
		fmt.Fprintf(os.Stderr, "mfa-keys: %v\n", err)
		os.Exit(1)
	}
}

// Reason bounds, as the API's operator reasons.
const (
	minReason = 10
	maxReason = 500
)

func run(ctx context.Context, args []string, out io.Writer, getenv func(string) string) error {
	if len(args) == 0 {
		return errors.New("usage: mfa-keys status | mfa-keys reseal --reason \"<why>\"")
	}
	cmd, rest := args[0], args[1:]
	var reason string
	switch cmd {
	case "status":
	case "reseal":
		fs := flag.NewFlagSet("reseal", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		fs.StringVar(&reason, "reason", "", "why the factors move (10 to 500 characters)")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		reason = strings.TrimSpace(reason)
		if n := len([]rune(reason)); n < minReason || n > maxReason {
			return fmt.Errorf("--reason must be %d to %d characters", minReason, maxReason)
		}
	default:
		return fmt.Errorf("unknown command %q (status, reseal)", cmd)
	}
	dsn := getenv("LEADKART_POSTGRES__DSN")
	if dsn == "" {
		return errors.New("LEADKART_POSTGRES__DSN required")
	}
	box, err := keyring(getenv("LEADKART_IDENTITY__MFA_KEYS"))
	if err != nil {
		return err
	}
	pool, err := pg.NewPool(ctx, dsn, pg.PoolConfig{})
	if err != nil {
		return fmt.Errorf("open db: %w", err)
	}
	defer pool.Close()

	repo := adapters.NewMfaRepositoryPG(pool, pg.NewTransactor(pool))
	if cmd == "status" {
		return status(ctx, repo, box.FrontKeyID(), out)
	}
	return reseal(ctx, repo, box, reason, out)
}

// keyring parses the MFA keyring; it must not be empty (nothing can be opened without it).
func keyring(raw string) (*adapters.MfaSecretBox, error) {
	ring, err := config.IdentityConfig{MfaKeys: raw}.MfaKeyring()
	if err != nil {
		return nil, err
	}
	if len(ring) == 0 {
		return nil, errors.New("LEADKART_IDENTITY__MFA_KEYS required (the keyring, front key first)")
	}
	keys := make([]adapters.MfaKey, len(ring))
	for i, k := range ring {
		keys[i] = adapters.MfaKey{ID: k.ID, Secret: k.Key}
	}
	return adapters.NewMfaSecretBox(keys)
}

// status prints, per key id, the unrevoked factors it seals and the live recovery codes it answers for.
func status(ctx context.Context, repo *adapters.MfaRepositoryPG, front string, out io.Writer) error {
	use, err := repo.CountByKey(ctx)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(use))
	for k := range use {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		mark := ""
		if k == front {
			mark = " (front)"
		}
		if _, err := fmt.Fprintf(out, "%s%s factors=%d recovery_codes=%d\n", k, mark, use[k].Factors, use[k].RecoveryCodes); err != nil {
			return err
		}
	}
	return nil
}

// reseal moves every unrevoked factor to the front key, each with its audit row.
func reseal(ctx context.Context, repo *adapters.MfaRepositoryPG, box mfa.SecretBox, reason string, out io.Writer) error {
	moved, err := adapters.ResealMfaFactors(ctx, repo, box, reason, time.Now)
	if err != nil {
		return fmt.Errorf("%d moved before: %w", moved, err)
	}
	_, err = fmt.Fprintf(out, "resealed %d factor(s) under %s\n", moved, box.FrontKeyID())
	return err
}
