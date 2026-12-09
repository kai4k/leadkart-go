package pg_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

func TestIsDeadlock_OnlyTheDeadlockSQLState(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err  error
		want bool
	}{
		"deadlock, wrapped":     {fmt.Errorf("tx: %w", &pgconn.PgError{Code: pg.SQLStateDeadlockDetected}), true},
		"serialization failure": {&pgconn.PgError{Code: pg.SQLStateSerializationFailure}, false},
		"not a pg error":        {errors.New("boom"), false},
		"nil":                   {nil, false},
	} {
		if got := pg.IsDeadlock(c.err); got != c.want {
			t.Errorf("%s: IsDeadlock = %v, want %v", name, got, c.want)
		}
	}
}
