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

// Begin is what every per-row kind checks of a chunk before anything is read, in order: exactly one
// author, a retry's import, a commit's command id, then the company's budget (a retry runs inside
// another command and spends none).
func TestBegin(t *testing.T) {
	t.Parallel()
	member := bulkimport.Actor{MembershipID: uuid.New()}
	imp, cmd := uuid.New(), uuid.New()
	for _, tc := range []struct {
		name   string
		s      bulkimporthttp.Start
		ok     bool
		want   error
		spends bool
	}{
		{"a dry run", bulkimporthttp.Start{Tenant: "t1", Actor: member, ImportID: imp, DryRun: true}, true, nil, true},
		{"a commit", bulkimporthttp.Start{Tenant: "t1", Actor: member, ImportID: imp, CommandID: cmd}, true, nil, true},
		{"a retry", bulkimporthttp.Start{Tenant: "t1", Actor: member, ImportID: imp, Retry: true}, true, nil, false},
		{"no author", bulkimporthttp.Start{Tenant: "t1", ImportID: imp, DryRun: true}, true, completeness.ErrAuthor, false},
		{"two authors", bulkimporthttp.Start{Tenant: "t1", Actor: bulkimport.Actor{MembershipID: uuid.New(), OperatorPersonID: uuid.New()}, ImportID: imp, DryRun: true}, true, completeness.ErrAuthor, false},
		{"a retry without its import", bulkimporthttp.Start{Tenant: "t1", Actor: member, Retry: true}, true, bulkimport.ErrRetryWithoutImport, false},
		{"a commit without a command id", bulkimporthttp.Start{Tenant: "t1", Actor: member, ImportID: imp}, true, bulkimport.ErrCommandIDRequired, false},
	} {
		l := &fakeLimiter{ok: tc.ok}
		err := bulkimporthttp.Begin(l, tc.s)
		if tc.want == nil {
			require.NoError(t, err, tc.name)
		} else {
			require.ErrorIs(t, err, tc.want, tc.name)
		}
		require.Equal(t, tc.spends, len(l.keys) == 1, tc.name)
	}
	var limited *bulkimporthttp.RateLimitedError
	require.ErrorAs(t, bulkimporthttp.Begin(&fakeLimiter{}, bulkimporthttp.Start{Tenant: "t1", Actor: member, ImportID: imp, DryRun: true}), &limited)
}
