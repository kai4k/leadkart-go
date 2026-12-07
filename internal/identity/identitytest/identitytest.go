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
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
)

// GetSecurityStamp returns the live security_stamp value stored on
// the identity.persons row for the supplied personID. Used by E2E
// fixtures that mint synthetic JWTs needing the freshness-check
// middleware to accept them.
//
// Failure (query error) calls t.Fatalf — callers should treat the
// returned stamp as authoritative.
func GetSecurityStamp(t testing.TB, pool *pgxpool.Pool, personID string) string {
	t.Helper()
	var stamp string
	const q = `SELECT security_stamp::text FROM identity.persons WHERE id = $1`
	if err := pool.QueryRow(t.Context(), q, personID).Scan(&stamp); err != nil {
		t.Fatalf("identitytest.GetSecurityStamp(%s): %v", personID, err)
	}
	return stamp
}

// CurrentSession returns the person's one current session (the refresh-token family of
// their last sign-in; one device at a time), for E2E fixtures that mint an access token
// by hand: the token's family_id must name it or every authenticated route answers 401.
// A person who has never signed in is given one (a fresh id, as if they had signed in
// on a device with no refresh family in play), so a hand-minted token of a fixture
// person passes the session check. Call it before the person's first request: the
// session guard is cached for 30 s.
func CurrentSession(t testing.TB, pool *pgxpool.Pool, personID string) string {
	t.Helper()
	var session string
	const q = `UPDATE identity.persons
	           SET    current_session_id = COALESCE(current_session_id, gen_random_uuid())
	           WHERE  id = $1
	           RETURNING current_session_id::text`
	if err := pool.QueryRow(t.Context(), q, personID).Scan(&session); err != nil {
		t.Fatalf("identitytest.CurrentSession(%s): %v", personID, err)
	}
	return session
}

// ClearMustChangePassword clears the forced-password-change flag of the person
// with this email, without touching the credential or the security stamp. Since
// the API enforces the flag (plan D8), a person created with a temporary password
// (RegisterTenant, CreateUser) can only call change-password until it is cleared;
// fixtures that need an ordinary logged-in member call this before the login so
// the many tests that are not about the forced change keep their one-login flow.
// A temporary password's lifetime goes with the flag, as a completed change ends it
// (and the table's CHECK requires). Exactly one row must change.
func ClearMustChangePassword(t testing.TB, pool *pgxpool.Pool, email string) {
	t.Helper()
	tag, err := pool.Exec(t.Context(),
		`UPDATE identity.persons SET must_change_password = false, temporary_password_expires_at = NULL WHERE email = lower($1)`, email)
	if err != nil {
		t.Fatalf("identitytest.ClearMustChangePassword(%s): %v", email, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("identitytest.ClearMustChangePassword(%s): %d rows changed, want 1", email, tag.RowsAffected())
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

// RestoreTemporaryPassword makes the person's current password a temporary one again (must
// change, living until expiresAt), without touching the hash or the security stamp: a fixture
// that cleared the flag to act as the person ([ClearMustChangePassword]) puts the temporary
// credential back to assert what a departure does to it. Exactly one row must change.
func RestoreTemporaryPassword(t testing.TB, pool *pgxpool.Pool, personID string, expiresAt time.Time) {
	t.Helper()
	const q = `UPDATE identity.persons SET must_change_password = true, temporary_password_expires_at = $2 WHERE id = $1`
	tag, err := pool.Exec(t.Context(), q, personID, expiresAt)
	if err != nil {
		t.Fatalf("identitytest.RestoreTemporaryPassword(%s): %v", personID, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("identitytest.RestoreTemporaryPassword(%s): %d rows changed, want 1", personID, tag.RowsAffected())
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
