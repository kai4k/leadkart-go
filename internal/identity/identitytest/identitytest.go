// arch-test:raw-sql-reason — mints the login and the current session a hand-made access token has to match: a jsonb session map
//   that no query handler writes.

// Package identitytest holds typed read-side helpers for integration
// tests that need to assert on identity-schema state without each
// caller re-deriving the same raw SQL.
//
// Why this package exists: see audittest + messagingtest — the
// broader rationale is "tests get the same typed-helper discipline
// as production (sqlc + adapters); no raw SQL in test files".
//
// The companion arch test TestArch_NoRawSQLInTests enforces it.
package identitytest

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Person is one identity.persons fixture. A blank ID, Email or name is filled
// by [SeedPerson] with a generated value; there is no other required field, so
// a caller that only needs "a person exists" writes [Person{}].
type Person struct {
	ID        string // persons.id
	Email     string // persons.email, unique
	FirstName string
	LastName  string
}

// SeedPerson writes one identity.persons row and answers its id. It goes
// through the shipped query the repository's create path uses
// ([db.Queries.InsertPerson]), so a fixture cannot drift from the column list,
// cannot miss a NOT NULL the schema grew later, and cannot seed a row the
// application could not itself produce. Persons are global, not tenant-scoped:
// no tenant transaction is needed, exactly as the sign-up path writes them.
// Callers clean up with [github.com/leadkart/leadkart-go/internal/common/pgtest.GiveBack].
func SeedPerson(t testing.TB, pool *pgxpool.Pool, p Person) string {
	t.Helper()
	if p.ID == "" {
		p.ID = ids.NewV7().String()
	}
	if p.Email == "" {
		p.Email = p.ID + "@identitytest.local"
	}
	if p.FirstName == "" {
		p.FirstName = "Test"
	}
	if p.LastName == "" {
		p.LastName = "Person"
	}
	id, err := pgconv.ParseUUID("person id", p.ID)
	require.NoErrorf(t, err, "identitytest.SeedPerson: fixture id %q", p.ID)
	require.NoErrorf(t, db.New(pool).InsertPerson(t.Context(), db.InsertPersonParams{
		ID:        id,
		Email:     p.Email,
		FirstName: p.FirstName,
		LastName:  p.LastName,
		IsActive:  true,
		CreatedAt: pgconv.PgRequiredTimestamp(time.Now()),
		// NOT NULL with a CHECK that it is a JSON object: an empty map, not NULL.
		CurrentSessions: []byte("{}"),
	}), "identitytest.SeedPerson(%s)", p.Email)
	return p.ID
}

// Session ensures the person has an open current session in tenantID (one per company: one
// device per login, persons.current_sessions) and answers its id and the security stamp of the
// person's login in that company (ADR 0079 amendment, 2026-12-09: a
// login is (company, email); the session guard checks the stamp of the login of the company the
// session is in). For E2E fixtures that mint an access token by hand: the token's family_id and
// security_stamp must be these or every authenticated route answers 401. A current session in
// tenantID that is still open is kept; otherwise one is opened (a family row, as a sign-in on a
// device writes). A membership with no login yet is given one (a fresh stamp, no password).
// Call it before the person's first request: the session guard is cached for 30 s.
func Session(t testing.TB, pool *pgxpool.Pool, personID string, tenantID tenant.ID) (session, stamp string) {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("identitytest.Session: begin: %v", err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck // rollback after commit is a no-op
	rlstest.SetSessionPlatformLocal(t, t.Context(), tx)
	const ensureLogin = `INSERT INTO identity.membership_logins (membership_id, security_stamp, updated_at)
		SELECT m.id, gen_random_uuid(), now() FROM identity.tenant_memberships m
		WHERE  m.person_id = $1 AND m.tenant_id = $2
		ON CONFLICT (membership_id) DO NOTHING`
	if _, err := tx.Exec(t.Context(), ensureLogin, personID, tenantID.String()); err != nil {
		t.Fatalf("identitytest.Session(%s): login: %v", personID, err)
	}
	const readStamp = `SELECT l.security_stamp::text FROM identity.membership_logins l
		JOIN identity.tenant_memberships m ON m.id = l.membership_id
		WHERE m.person_id = $1 AND m.tenant_id = $2`
	if err := tx.QueryRow(t.Context(), readStamp, personID, tenantID.String()).Scan(&stamp); err != nil {
		t.Fatalf("identitytest.Session(%s): no membership in %s: %v", personID, tenantID, err)
	}
	const current = `SELECT f.id::text FROM identity.persons p
		JOIN identity.refresh_token_families f ON f.id = (p.current_sessions ->> $2::text)::uuid
		WHERE p.id = $1 AND f.tenant_id = $2::text::uuid AND f.revoked_at IS NULL`
	err = tx.QueryRow(t.Context(), current, personID, tenantID.String()).Scan(&session)
	if errors.Is(err, pgx.ErrNoRows) {
		const open = `WITH f AS (
			INSERT INTO identity.refresh_token_families (id, person_id, tenant_id, device_label, created_at, last_used_at)
			VALUES (gen_random_uuid(), $1, $2::text::uuid, 'identitytest', now(), now()) RETURNING id)
			UPDATE identity.persons
			SET    current_sessions = current_sessions || jsonb_build_object($2::text, (SELECT id::text FROM f))
			WHERE  id = $1
			RETURNING current_sessions ->> $2::text`
		err = tx.QueryRow(t.Context(), open, personID, tenantID.String()).Scan(&session)
	}
	if err != nil {
		t.Fatalf("identitytest.Session(%s): session: %v", personID, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("identitytest.Session: commit: %v", err)
	}
	return session, stamp
}

// ClearMustChangePassword clears the forced-password-change flag of every login of the
// person with this email (one per company since ADR 0079's 2026-12-09 amendment), without
// touching the credential or the security stamp. Since the API enforces the flag (plan D8), a
// person created with a temporary password (RegisterTenant, CreateUser) can only call
// change-password until it is cleared; fixtures that need an ordinary logged-in member call
// this before the login so the many tests that are not about the forced change keep their
// one-login flow. A temporary password's lifetime goes with the flag, as a completed change
// ends it (and the table's CHECK requires). At least one login must change.
func ClearMustChangePassword(t testing.TB, pool *pgxpool.Pool, email string) {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("identitytest.ClearMustChangePassword: begin: %v", err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck // rollback after commit is a no-op
	rlstest.SetSessionPlatformLocal(t, t.Context(), tx)
	const q = `UPDATE identity.membership_logins l
		SET    must_change_password = false, temporary_password_expires_at = NULL
		FROM   identity.tenant_memberships m JOIN identity.persons p ON p.id = m.person_id
		WHERE  m.id = l.membership_id AND p.email = lower($1)`
	tag, err := tx.Exec(t.Context(), q, email)
	if err != nil {
		t.Fatalf("identitytest.ClearMustChangePassword(%s): %v", email, err)
	}
	if tag.RowsAffected() == 0 {
		t.Fatalf("identitytest.ClearMustChangePassword(%s): the person has no login", email)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("identitytest.ClearMustChangePassword: commit: %v", err)
	}
}

// SetPermissionRequestPermission rewrites the permission name stored on one
// permission-request row, in a platform-scoped transaction (the application
// role is bound by row-level security). It exists to put a row into the shape
// older code stored, so tests can prove the current code refuses to act on
// it. Exactly one row must change.
func SetPermissionRequestPermission(t testing.TB, pool *pgxpool.Pool, requestID, permission string) {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("identitytest.SetPermissionRequestPermission: begin: %v", err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck // rollback after commit is a no-op
	rlstest.SetSessionPlatformLocal(t, t.Context(), tx)
	const q = `UPDATE identity.permission_requests SET permission_constant = $1 WHERE id = $2`
	tag, err := tx.Exec(t.Context(), q, permission, requestID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("identitytest.SetPermissionRequestPermission(%s): rows %d err %v, want exactly 1 row", requestID, tag.RowsAffected(), err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("identitytest.SetPermissionRequestPermission: commit: %v", err)
	}
}

// CountFamilyTokens returns how many token rows the refresh-token family that
// holds the token with this SHA-256 hash has: one per generation, so a grace
// replay (which only moves the consumed token's replay counter) leaves it unchanged.
func CountFamilyTokens(t testing.TB, pool *pgxpool.Pool, tokenHash string) int {
	t.Helper()
	var n int
	const q = `SELECT count(*) FROM identity.refresh_tokens
		WHERE family_id = (SELECT family_id FROM identity.refresh_tokens WHERE token_hash = $1)`
	if err := pool.QueryRow(t.Context(), q, tokenHash).Scan(&n); err != nil {
		t.Fatalf("identitytest.CountFamilyTokens: %v", err)
	}
	return n
}

// RestoreTemporaryPassword makes the current password of the membership's login a temporary
// one again (must change, living until expiresAt), without touching the hash or the security
// stamp: a fixture that cleared the flag to act as the person ([ClearMustChangePassword]) puts
// the temporary credential back to assert what a departure does to it. Exactly one row must
// change.
func RestoreTemporaryPassword(t testing.TB, pool *pgxpool.Pool, membershipID string, expiresAt time.Time) {
	t.Helper()
	const q = `UPDATE identity.membership_logins SET must_change_password = true, temporary_password_expires_at = $2 WHERE membership_id = $1`
	tag, err := pool.Exec(t.Context(), q, membershipID, expiresAt)
	if err != nil {
		t.Fatalf("identitytest.RestoreTemporaryPassword(%s): %v", membershipID, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("identitytest.RestoreTemporaryPassword(%s): %d rows changed, want 1", membershipID, tag.RowsAffected())
	}
}

// CountPersonsWithEmail returns how many person rows hold this address (case-insensitive), for
// races that must leave exactly one person behind an address.
func CountPersonsWithEmail(t testing.TB, pool *pgxpool.Pool, email string) int {
	t.Helper()
	var n int
	const q = `SELECT count(*) FROM identity.persons WHERE email = lower($1)`
	if err := pool.QueryRow(t.Context(), q, email).Scan(&n); err != nil {
		t.Fatalf("identitytest.CountPersonsWithEmail(%s): %v", email, err)
	}
	return n
}

// CountMfaFactors returns how many second factors of the person are live and how many revoked
// (production lane Task 14: a new sign-in enrolment revokes the earlier challenge's factor).
func CountMfaFactors(t testing.TB, pool *pgxpool.Pool, personID string) (live, revoked int) {
	t.Helper()
	const q = `SELECT count(*) FILTER (WHERE revoked_at IS NULL), count(*) FILTER (WHERE revoked_at IS NOT NULL)
		FROM identity.mfa_factors WHERE person_id = $1`
	if err := pool.QueryRow(t.Context(), q, personID).Scan(&live, &revoked); err != nil {
		t.Fatalf("identitytest.CountMfaFactors(%s): %v", personID, err)
	}
	return live, revoked
}

// CountUsedRecoveryCodes returns how many recovery codes of the person's factors were spent.
func CountUsedRecoveryCodes(t testing.TB, pool *pgxpool.Pool, personID string) int {
	t.Helper()
	var n int
	const q = `SELECT count(*) FROM identity.mfa_recovery_codes c
		JOIN identity.mfa_factors f ON f.id = c.factor_id WHERE f.person_id = $1 AND c.used_at IS NOT NULL`
	if err := pool.QueryRow(t.Context(), q, personID).Scan(&n); err != nil {
		t.Fatalf("identitytest.CountUsedRecoveryCodes(%s): %v", personID, err)
	}
	return n
}

// SettlePassword makes every login of the person with this email hold a password older than the lockout
// window (the person's own and settled: a sign-in with it trusts the browser, ADR 0079 amendment, the known
// browser). A password a fixture just typed was set a moment ago and trusts no browser. At least one login
// must change.
func SettlePassword(t testing.TB, pool *pgxpool.Pool, email string) {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("identitytest.SettlePassword: begin: %v", err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck // rollback after commit is a no-op
	rlstest.SetSessionPlatformLocal(t, t.Context(), tx)
	const q = `UPDATE identity.membership_logins l
		SET    password_set_at = now() - interval '1 hour'
		FROM   identity.tenant_memberships m JOIN identity.persons p ON p.id = m.person_id
		WHERE  m.id = l.membership_id AND p.email = lower($1)`
	tag, err := tx.Exec(t.Context(), q, email)
	if err != nil {
		t.Fatalf("identitytest.SettlePassword(%s): %v", email, err)
	}
	if tag.RowsAffected() == 0 {
		t.Fatalf("identitytest.SettlePassword(%s): the person has no login", email)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("identitytest.SettlePassword: commit: %v", err)
	}
}
