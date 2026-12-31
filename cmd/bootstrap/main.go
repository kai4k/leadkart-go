// Package main is the LeadKart bootstrap CLI.
//
// One-shot tool that idempotently provisions the platform-tier rows
// every fresh environment needs: the platform tenant, the SuperAdmin
// role, the bootstrap operator Person, their Membership, and the
// Person↔Role assignment; then the platform company's settings (GST rates).
//
// Why this lives outside of `migrations/`: per the canon split
// (Stripe / Plaid / GitHub), schema migrations stay pure-SQL +
// data-free. Data seeding goes through a CLI run once per
// environment by the operator (or once-per-env in CI/CD). This
// keeps migrations deterministic + reversible, and keeps secret
// reads (the SuperAdmin password) out of the schema-management path.
//
// Idempotency: every INSERT carries an ON CONFLICT branch keyed on
// the natural UNIQUE constraint, so re-running against an already-
// bootstrapped database is a safe no-op. Tools like `kubectl run`
// or `docker compose run --rm` can call this on every deploy
// without harm.
//
// An existing person is attached only when they already are the
// platform SuperAdmin and can sign in: an active person, not globally suspended, with
// an active platform membership and an active SuperAdmin role (a re-run; their credential is never
// replaced). A person who merely has the configured address, e.g. the
// SuperAdmin's old email after an email change, now a company
// member's, is refused and nothing is written (re-review 2 RR2-I1):
// keep LEADKART_SUPERADMIN__EMAIL at the SuperAdmin's current email.
// A SuperAdmin whose platform membership or SuperAdmin role was
// deactivated, or whose person is inactive or globally suspended, is refused too (re-review 3
// N2, re-review 4 R1): bootstrap never restores access. It takes the
// platform tenant's authority lock before the person row (R3). The address is canonicalised as the API stores it (trimmed,
// lower case).
//
// Required env (skipped with WARN if absent):
//
//	LEADKART_POSTGRES__DSN              postgres connection string
//	LEADKART_SUPERADMIN__EMAIL          login email
//	LEADKART_SUPERADMIN__PASSWORD       plaintext; hashed via Argon2id
//
// Optional env:
//
//	LEADKART_SUPERADMIN__FIRST_NAME     default "Platform"
//	LEADKART_SUPERADMIN__LAST_NAME      default "SuperAdmin"
//
// Usage:
//
//	bootstrap                     # default: provision SuperAdmin
//	bootstrap --status            # report what's already provisioned (no writes)
//
// Production deploys:
//
//  1. Run after `migrate up` succeeds, before the api Deployment rolls.
//  2. Run ONCE per environment OR every deploy (idempotent either way).
//  3. Secret env vars come from the secrets manager, not committed files.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

const (
	envSuperAdminEmail = "LEADKART_SUPERADMIN__EMAIL"
	// gosec G101 false positive: this is the NAME of an env var read
	// at runtime, not a hardcoded password value.
	envSuperAdminPassword  = "LEADKART_SUPERADMIN__PASSWORD" //nolint:gosec // G101: env var name, not a credential
	envSuperAdminFirstName = "LEADKART_SUPERADMIN__FIRST_NAME"
	envSuperAdminLastName  = "LEADKART_SUPERADMIN__LAST_NAME"

	platformTenantSlug = "platform"
	platformLegalName  = "LeadKart Platform"
	platformDispName   = "Platform"

	superAdminRoleName = "SuperAdmin"
	// Level 0 is the Owner tier and belongs to the system CompanyOwner role alone:
	// the authority policy ranks every other level-0 role as 1, and migration
	// 20261119000001 re-levels existing ones to 1. Seed 1 so a fresh and a
	// migrated environment agree.
	superAdminHierarchyLevel = 1
)

func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintf(os.Stderr, "bootstrap: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	statusOnly := flag.Bool("status", false, "report current bootstrap state without writing")
	flag.Parse()

	dsn := os.Getenv("LEADKART_POSTGRES__DSN")
	if dsn == "" {
		dsn = os.Getenv("DATABASE_URL")
	}
	if dsn == "" {
		return errors.New("LEADKART_POSTGRES__DSN env var required")
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return fmt.Errorf("open db: %w", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("db ping: %w", err)
	}

	if *statusOnly {
		return reportStatus(ctx, db, logger)
	}

	address := strings.TrimSpace(os.Getenv(envSuperAdminEmail))
	password := os.Getenv(envSuperAdminPassword)
	if address == "" || password == "" {
		logger.WarnContext(ctx, "bootstrap skipped: SuperAdmin env vars not set",
			"required", []string{envSuperAdminEmail, envSuperAdminPassword},
		)
		return nil
	}

	firstName := strings.TrimSpace(os.Getenv(envSuperAdminFirstName))
	if firstName == "" {
		firstName = "Platform"
	}
	lastName := strings.TrimSpace(os.Getenv(envSuperAdminLastName))
	if lastName == "" {
		lastName = "SuperAdmin"
	}

	if err := checkSuperAdminPassword(password, address, firstName, lastName); err != nil {
		return err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	if err := seedSuperAdmin(ctx, tx, address, password, firstName, lastName, logger); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	committed = true

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open pool: %w", err)
	}
	defer pool.Close()
	return seedPlatformSettings(ctx, db, pool)
}

// checkSuperAdminPassword holds the first operator's password to the default
// password policy, like every other password set (ADR 0068 D13); the platform
// tenant has no stored policy to prefer yet. The error names the failed rules,
// never the password. about are the operator's email and names (context-specific
// words, refused like a common password).
func checkSuperAdminPassword(password string, about ...string) error {
	if err := tenant.DefaultPasswordPolicy().Check(password); err != nil {
		return fmt.Errorf("%s does not satisfy the password policy: %w", envSuperAdminPassword, err)
	}
	// The breached and common password block of every other password set (ADR 0068 D13
	// addendum). The documented dev password (LeadKart!Dev2026) passes it.
	breached, err := adapters.NewOfflinePasswordList().IsBreached(context.Background(), password)
	if err != nil {
		return fmt.Errorf("%s breach check: %w", envSuperAdminPassword, err)
	}
	if breached || passwordpolicy.BuiltOn(password, about...) {
		return fmt.Errorf("%s is a breached or common password (it appears in the bundled breach list); choose another", envSuperAdminPassword)
	}
	return nil
}

// seedSuperAdmin runs the five idempotent INSERTs in the order
// required by the FK graph: tenant → person → role → membership →
// role_assignment. The person is new, or already the platform
// SuperAdmin who can sign in ([superAdminPerson]); anyone else is refused.
// rawAddress is canonicalised as the domain does ([email.New]: trimmed,
// lower case), so a differently cased address finds the person who has it.
func seedSuperAdmin(ctx context.Context, tx *sql.Tx, rawAddress, password, firstName, lastName string, logger *slog.Logger) error {
	now := time.Now().UTC()
	addr, err := email.New(rawAddress)
	if err != nil {
		return fmt.Errorf("%s is not a valid email address: %w", envSuperAdminEmail, err)
	}
	address := addr.String()

	// 1. Platform tenant. admin_email column was dropped in migration
	// 20260507000008 — current admin email is derived at read time
	// via JOIN through CompanyOwner role → person.email.
	tenantID := ids.NewV7().String()
	// An existing row is read, never updated: a (no-op) update would hold the row's lock until
	// the transaction ends, and a concurrent revoke, holding the authority lock this run waits
	// for, needs that row (the memberships' foreign key): a deadlock (re-review 4 follow-through).
	// Two statements, not one: when another first run has inserted the row and not yet committed,
	// the insert waits for it and then does nothing, and a SELECT in the same statement would still
	// read the snapshot taken before that commit and miss the row. The next statement takes a new
	// snapshot (READ COMMITTED) and sees it (re-review 5 M3). No row even then means the other run
	// rolled back: insert once more.
	for attempt := 0; ; attempt++ {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO identity.tenants (
			    id, slug, legal_name, display_name, status,
			    created_at, activated_at
			) VALUES ($1, $2, $3, $4, 'active', $5, $5)
			ON CONFLICT (slug) DO NOTHING
		`, tenantID, platformTenantSlug, platformLegalName, platformDispName, now); err != nil {
			return fmt.Errorf("upsert platform tenant: %w", err)
		}
		err := tx.QueryRowContext(ctx, `SELECT id FROM identity.tenants WHERE slug = $1`, platformTenantSlug).Scan(&tenantID)
		if err == nil {
			break
		}
		if !errors.Is(err, sql.ErrNoRows) || attempt >= 1 {
			return fmt.Errorf("upsert platform tenant: %w", err)
		}
	}

	// 2. SuperAdmin Person.
	personID, hash, err := superAdminPerson(ctx, tx, tenantID, address, password, firstName, lastName, now)
	if err != nil {
		return err
	}

	// 3. SuperAdmin Role under platform tenant.
	roleID := ids.NewV7().String()
	if err := tx.QueryRowContext(ctx, `
		WITH ins AS (
		    INSERT INTO identity.roles (
		        id, tenant_id, name, is_system_default, is_super_admin,
		        hierarchy_level, permissions, created_at
		    ) VALUES ($1, $2, $3, true, true, $4, '[]'::jsonb, $5)
		    ON CONFLICT (tenant_id, name) WHERE is_active DO NOTHING
		    RETURNING id
		)
		SELECT id FROM ins
		UNION ALL
		SELECT id FROM identity.roles
		WHERE  tenant_id = $2 AND name = $3 AND is_active
		LIMIT  1
	`, roleID, tenantID, superAdminRoleName, superAdminHierarchyLevel, now).
		Scan(&roleID); err != nil {
		return fmt.Errorf("upsert role: %w", err)
	}

	// 4. Membership.
	membershipID := ids.NewV7().String()
	if err := tx.QueryRowContext(ctx, `
		WITH ins AS (
		    INSERT INTO identity.tenant_memberships (
		        id, person_id, tenant_id, status, joined_at
		    ) VALUES ($1, $2, $3, 'active', $4)
		    ON CONFLICT (person_id, tenant_id) DO NOTHING
		    RETURNING id
		)
		SELECT id FROM ins
		UNION ALL
		SELECT id FROM identity.tenant_memberships
		WHERE  person_id = $2 AND tenant_id = $3
		LIMIT  1
	`, membershipID, personID, tenantID, now).
		Scan(&membershipID); err != nil {
		return fmt.Errorf("upsert membership: %w", err)
	}

	// 4b. The membership's login (ADR 0079 amendment: a login is (company, email)): a new
	// SuperAdmin signs in to the platform company with the configured password; a re-run keeps
	// the login there is.
	if hash != "" {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO identity.membership_logins (membership_id, password_hash, security_stamp, updated_at)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (membership_id) DO NOTHING
		`, membershipID, hash, ids.NewV7().String(), now); err != nil {
			return fmt.Errorf("upsert login: %w", err)
		}
	}

	// 5. Role assignment.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO identity.role_assignments (
		    membership_id, role_id, tenant_id, assigned_at
		) VALUES ($1, $2, $3, $4)
		ON CONFLICT (membership_id, role_id) DO NOTHING
	`, membershipID, roleID, tenantID, now); err != nil {
		return fmt.Errorf("upsert role assignment: %w", err)
	}

	// 6. The audit row of a created Super Admin (review AUD M-8, ADR 0087), in this transaction: no Super
	// Admin without its row. A re-run creates nobody (no hash) and writes none.
	if hash != "" {
		if err := auditSuperAdminCreated(ctx, tx, tenantID, personID, membershipID, roleID, now); err != nil {
			return err
		}
	}

	logger.InfoContext(ctx, "SuperAdmin bootstrapped",
		"tenant_id", tenantID,
		"person_id", personID,
		"membership_id", membershipID,
		"role_id", roleID,
		"email", address,
	)
	return nil
}

// auditSuperAdminCreated writes the bootstrap.super_admin_created row: no actor (a deploy runs
// bootstrap), the platform company, and the new person, membership and role ids; never the email or
// the password.
func auditSuperAdminCreated(ctx context.Context, tx *sql.Tx, tenantID, personID, membershipID, roleID string, now time.Time) error {
	company, err := uuid.Parse(tenantID)
	if err != nil {
		return fmt.Errorf("audit the Super Admin: %w", err)
	}
	err = audit.Insert(audit.Entry{
		Action: audit.ActionBootstrapSuperAdminCreated, UserID: uuid.Nil, TenantID: company, OccurredAtUTC: now, Succeeded: true,
		Payload: audit.NewPayload(audit.SuperAdminCreated{PersonID: personID, MembershipID: membershipID, RoleID: roleID, Source: "cmd/bootstrap"}),
	}, func(query string, args ...any) error {
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	})
	if err != nil {
		return fmt.Errorf("audit the Super Admin: %w", err)
	}
	return nil
}

// superAdminPerson answers the SuperAdmin's person: a new one and the configured password's hash
// (for the platform membership's login), or the person who has the address when they already are
// the platform SuperAdmin and no hash (a re-run; their credential is theirs, never replaced). A person who has the address and is not the SuperAdmin
// (the SuperAdmin's old email, freed by an email change and given to a company's member with a
// password someone else chose) is refused, and nothing is written (re-review 2 RR2-I1): the
// operator points LEADKART_SUPERADMIN__EMAIL at the SuperAdmin's current email or a new address.
// A SuperAdmin whose platform membership or SuperAdmin role was deactivated is refused with its own
// message (re-review 3 N2): bootstrap never restores access; that is a staff decision through the
// API. A SuperAdmin whose person is inactive or globally suspended cannot sign in either and is refused the same way
// (re-review 4 R1). The platform tenant's authority lock is taken first, then the person row
// (FOR UPDATE), both held until the transaction ends: the order every authority command uses
// (tenant lock, membership, person), so a revoke or deactivation cannot commit between this
// check and step 5's grant, and the two cannot deadlock (re-review 4 R3).
func superAdminPerson(ctx context.Context, tx *sql.Tx, platformTenantID, address, password, firstName, lastName string, now time.Time) (personID, hash string, err error) {
	if _, err := tx.ExecContext(ctx, adapters.LockTenantAuthoritySQL, platformTenantID); err != nil {
		return "", "", fmt.Errorf("lock the platform tenant's authority: %w", err)
	}
	var (
		existing  string
		suspended bool
		active    bool
	)
	err = tx.QueryRowContext(ctx, `SELECT id, is_globally_suspended, is_active FROM identity.persons WHERE email = $1 FOR UPDATE`, address).Scan(&existing, &suspended, &active)
	switch {
	case err == nil:
		var wasSuperAdmin, isSuperAdmin bool
		if err := tx.QueryRowContext(ctx, `
			SELECT count(*) > 0,
			       COALESCE(bool_or(m.status = 'active' AND r.is_active), false)
			FROM   identity.tenant_memberships m
			JOIN   identity.role_assignments ra ON ra.membership_id = m.id
			JOIN   identity.roles r ON r.id = ra.role_id AND r.tenant_id = m.tenant_id
			WHERE  m.person_id = $1 AND m.tenant_id = $2 AND r.is_super_admin
		`, existing, platformTenantID).Scan(&wasSuperAdmin, &isSuperAdmin); err != nil {
			return "", "", fmt.Errorf("check the existing person: %w", err)
		}
		switch {
		case !wasSuperAdmin:
			return "", "", fmt.Errorf("%s names an existing person who is not the platform SuperAdmin; bootstrap attaches nobody: set it to the SuperAdmin's current email or to a new address", envSuperAdminEmail)
		case !isSuperAdmin:
			return "", "", fmt.Errorf("%s names the platform SuperAdmin, deactivated (their platform membership or SuperAdmin role); bootstrap never restores access: reactivate them through the API or set it to a new address", envSuperAdminEmail)
		case !active:
			return "", "", fmt.Errorf("%s names the platform SuperAdmin, whose person is inactive (they cannot sign in); bootstrap never restores access and no API reactivates a person: set it to a new address", envSuperAdminEmail)
		case suspended:
			return "", "", fmt.Errorf("%s names the platform SuperAdmin, globally suspended (they cannot sign in); bootstrap never restores access: lift the suspension through the API or set it to a new address", envSuperAdminEmail)
		}
		return existing, "", nil
	case !errors.Is(err, sql.ErrNoRows):
		return "", "", fmt.Errorf("look up person: %w", err)
	}
	hash, err = argon2.Hash(password)
	if err != nil {
		return "", "", fmt.Errorf("hash password: %w", err)
	}
	personID = ids.NewV7().String()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO identity.persons (
		    id, email, first_name, last_name, is_active, created_at
		) VALUES ($1, $2, $3, $4, true, $5)
	`, personID, address, firstName, lastName, now); err != nil {
		return "", "", fmt.Errorf("insert person: %w", err)
	}
	return personID, hash, nil
}

// reportStatus runs read-only queries to confirm whether the
// platform tenant + SuperAdmin role + Person all exist. Useful for
// CI dry-runs + ops triage.
func reportStatus(ctx context.Context, db *sql.DB, logger *slog.Logger) error {
	var (
		tenantID  sql.NullString
		roleID    sql.NullString
		personID  sql.NullString
		hasMember bool
		hasAssign bool
	)

	if err := db.QueryRowContext(ctx, `
		SELECT id FROM identity.tenants WHERE slug = $1
	`, platformTenantSlug).Scan(&tenantID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("status: tenant lookup: %w", err)
	}
	if tenantID.Valid {
		_ = db.QueryRowContext(ctx, `
			SELECT id FROM identity.roles
			WHERE  tenant_id = $1 AND name = $2 AND is_active
		`, tenantID.String, superAdminRoleName).Scan(&roleID)
	}
	if addr, err := email.New(os.Getenv(envSuperAdminEmail)); err == nil {
		_ = db.QueryRowContext(ctx, `
			SELECT id FROM identity.persons WHERE email = $1
		`, addr.String()).Scan(&personID)
	}
	if tenantID.Valid && personID.Valid {
		_ = db.QueryRowContext(ctx, `
			SELECT EXISTS(
			    SELECT 1 FROM identity.tenant_memberships
			    WHERE person_id = $1 AND tenant_id = $2
			)
		`, personID.String, tenantID.String).Scan(&hasMember)
	}
	if hasMember && roleID.Valid {
		_ = db.QueryRowContext(ctx, `
			SELECT EXISTS(
			    SELECT 1 FROM identity.role_assignments ra
			    JOIN   identity.tenant_memberships m ON m.id = ra.membership_id
			    WHERE  m.person_id = $1 AND ra.role_id = $2
			)
		`, personID.String, roleID.String).Scan(&hasAssign)
	}

	logger.InfoContext(ctx, "bootstrap status",
		"platform_tenant_exists", tenantID.Valid,
		"superadmin_role_exists", roleID.Valid,
		"superadmin_person_exists", personID.Valid,
		"membership_exists", hasMember,
		"assignment_exists", hasAssign,
		"fully_bootstrapped", tenantID.Valid && roleID.Valid && personID.Valid && hasMember && hasAssign,
	)
	return nil
}
