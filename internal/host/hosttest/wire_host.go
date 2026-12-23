package hosttest

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/host"
)

// lazyHostDeps are the host dependencies over a pool that never connects ([pgtest.LazyPool]): enough to
// build the wiring, whose adapters refuse a nil pool, without a database.
func LazyHostDeps(t *testing.T) host.HostDeps {
	t.Helper()
	return host.NewHostDeps(pgtest.LazyPool(t), nil, nil, time.Now)
}
