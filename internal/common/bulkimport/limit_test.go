package bulkimport_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// fakeLimiter records the keys it was asked about and answers ok / wait.
type fakeLimiter struct {
	keys []string
	ok   bool
	wait time.Duration
}

func (f *fakeLimiter) Allow(key string) (bool, time.Duration) {
	f.keys = append(f.keys, key)
	return f.ok, f.wait
}

func TestSpend_PerCompanyBucket(t *testing.T) {
	t.Parallel()
	l := &fakeLimiter{ok: true}
	require.NoError(t, bulkimport.Spend(l, "t1"))
	require.NoError(t, bulkimport.Spend(l, "t2"))
	require.Equal(t, []string{"bulk-import:t1", "bulk-import:t2"}, l.keys)

	refusing := &fakeLimiter{ok: false, wait: 1500 * time.Millisecond}
	err := bulkimport.Spend(refusing, "t1")
	var limited *bulkimport.RateLimitedError
	require.ErrorAs(t, err, &limited)
	require.Equal(t, 1500*time.Millisecond, limited.RetryAfter)
	require.Equal(t, []string{"bulk-import:t1"}, refusing.keys)
}
