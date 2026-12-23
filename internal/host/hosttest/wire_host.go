package hosttest

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/host"
)

// LazyHostDeps are the host dependencies over a pool that never connects ([pgtest.LazyPool]): enough to
// build the wiring, whose adapters refuse a nil pool, without a database.
func LazyHostDeps(t *testing.T) host.Deps {
	t.Helper()
	return host.NewDeps(pgtest.LazyPool(t), nil, nil, time.Now)
}
