//go:build integration

package hosttest

import (
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// apiDB is the one Postgres server of this test binary; every test takes its own database from it.
var apiDB = pgtest.Shared()
