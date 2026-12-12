package bulkimporthttp_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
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
	require.NoError(t, bulkimporthttp.Spend(l, "t1"))
	require.NoError(t, bulkimporthttp.Spend(l, "t2"))
	require.Equal(t, []string{"bulk-import:t1", "bulk-import:t2"}, l.keys)

	refusing := &fakeLimiter{ok: false, wait: 1500 * time.Millisecond}
	err := bulkimporthttp.Spend(refusing, "t1")
	var limited *bulkimporthttp.RateLimitedError
	require.ErrorAs(t, err, &limited)
	require.Equal(t, 1500*time.Millisecond, limited.RetryAfter)
	require.Equal(t, []string{"bulk-import:t1"}, refusing.keys)
}

// Admit checks the chunk's start before it spends: a chunk the start refuses (no author, a commit
// without its command id) spends nothing; an admitted one spends one chunk of its company's budget.
func TestAdmit(t *testing.T) {
	t.Parallel()
	member := bulkimport.Actor{MembershipID: uuid.New()}
	imp, cmd := uuid.New(), uuid.New()
	for _, tc := range []struct {
		name   string
		s      bulkimport.Start
		want   error
		spends bool
	}{
		{"a dry run", bulkimport.Start{Actor: member, ImportID: imp, DryRun: true}, nil, true},
		{"a commit", bulkimport.Start{Actor: member, ImportID: imp, CommandID: cmd}, nil, true},
		{"no author", bulkimport.Start{ImportID: imp, DryRun: true}, completeness.ErrAuthor, false},
		{"a commit without a command id", bulkimport.Start{Actor: member, ImportID: imp}, bulkimport.ErrCommandIDRequired, false},
	} {
		l := &fakeLimiter{ok: true}
		err := bulkimporthttp.Admit(l, "t1", tc.s)
		if tc.want == nil {
			require.NoError(t, err, tc.name)
		} else {
			require.ErrorIs(t, err, tc.want, tc.name)
		}
		require.Equal(t, tc.spends, len(l.keys) == 1, tc.name)
	}
	var limited *bulkimporthttp.RateLimitedError
	require.ErrorAs(t, bulkimporthttp.Admit(&fakeLimiter{}, "t1", bulkimport.Start{Actor: member, ImportID: imp, DryRun: true}), &limited)
}
