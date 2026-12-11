package pg_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

// fakeRows answers one row of values (text and bool columns), or none when row is nil.
type fakeRows struct {
	pgx.Rows
	row  []any
	read bool
}

func (r *fakeRows) Next() bool {
	if r.read || r.row == nil {
		return false
	}
	r.read = true
	return true
}

func (r *fakeRows) Scan(dest ...any) error {
	for i, d := range dest {
		switch p := d.(type) {
		case *string:
			*p = r.row[i].(string)
		case *bool:
			*p = r.row[i].(bool)
		default:
			return fmt.Errorf("scan into %T", d)
		}
	}
	return nil
}

func (r *fakeRows) Err() error { return nil }
func (r *fakeRows) Close()     {}

// scriptedDB answers the n-th query with answers[n] (nil or past the end: no row).
type scriptedDB struct {
	answers [][]any
	n       int
}

func (db *scriptedDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	var row []any
	if db.n < len(db.answers) {
		row = db.answers[db.n]
	}
	db.n++
	return &fakeRows{row: row}, nil
}

// Final re-review m5: both start-up repair messages, a missing grant and an extra privilege on an
// append-only table, name every migration that takes privileges away again, as the production
// checklist's repair does: an operator who follows either one ends with the boot check passing.
// (The integration test TestAppRoleHasPrivilegesOnEveryApplicationTable runs that repair.)
func TestVerifyApplicationPrivileges_BothRepairMessagesNameEveryMigrationThatTakesPrivilegesAway(t *testing.T) {
	t.Parallel()
	check := pg.PrivilegeCheck{Logger: slog.New(slog.DiscardHandler)}
	missing := pg.VerifyApplicationPrivileges(t.Context(), &scriptedDB{answers: [][]any{{"leadkart_app", false, "DELETE on crm.leads"}}}, check)
	require.ErrorContains(t, missing, "lacks DELETE on crm.leads")
	extra := pg.VerifyApplicationPrivileges(t.Context(), &scriptedDB{answers: [][]any{nil, nil, {"identity.membership_logins", "DELETE"}}}, check)
	require.ErrorContains(t, extra, "holds DELETE on table identity.membership_logins")
	checklist, err := os.ReadFile("../../../docs/deploy/production-checklist.md")
	require.NoError(t, err)

	require.NotEmpty(t, pg.PrivilegeRevokingMigrations())
	for _, m := range pg.PrivilegeRevokingMigrations() {
		assert.Contains(t, missing.Error(), m, "the missing-grant repair")
		assert.Contains(t, extra.Error(), m, "the extra-privilege repair")
		assert.Contains(t, string(checklist), "migrations/"+m, "the production checklist's repair")
		_, err := os.Stat("../../../migrations/" + m)
		assert.NoError(t, err, "a migration of the repository")
	}
}
