package adapters_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
)

func newUsedCaptchas(t *testing.T) (*adapters.UsedCaptchas, *adapters.UsedCaptchas, *miniredis.Miniredis) {
	t.Helper()
	srv := miniredis.RunT(t)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	replica := func() *adapters.UsedCaptchas {
		rdb := redis.NewClient(&redis.Options{Addr: srv.Addr(), MaxRetries: -1})
		t.Cleanup(func() { _ = rdb.Close() })
		hc, err := cache.New(cache.Config{L2: rdb, Logger: quiet})
		if err != nil {
			t.Fatalf("cache.New: %v", err)
		}
		t.Cleanup(hc.Close)
		return adapters.NewUsedCaptchas(hc, quiet, time.Now)
	}
	return replica(), replica(), srv
}

func TestUsedCaptchas_OnceAcrossReplicas(t *testing.T) {
	t.Parallel()
	a, b, srv := newUsedCaptchas(t)
	if !a.Claim(t.Context(), "sig-1", time.Minute) {
		t.Fatal("first claim refused")
	}
	if a.Claim(t.Context(), "sig-1", time.Minute) || b.Claim(t.Context(), "sig-1", time.Minute) {
		t.Fatal("a spent signature was claimed again")
	}
	if ttl := srv.TTL("identity:captcha:sig-1"); ttl != time.Minute {
		t.Fatalf("Redis TTL = %v, want 1m", ttl)
	}
}

// Redis down: sign-in goes on (as the in-memory login limits do), and one process
// still honours a challenge once.
func TestUsedCaptchas_RedisDownStillRefusesAReplayInProcess(t *testing.T) {
	t.Parallel()
	a, _, srv := newUsedCaptchas(t)
	srv.Close()
	if !a.Claim(t.Context(), "sig-2", time.Minute) {
		t.Fatal("first claim refused while Redis is down")
	}
	if a.Claim(t.Context(), "sig-2", time.Minute) {
		t.Fatal("replay accepted while Redis is down")
	}
}

// Redis down and the record full: a signature that cannot be recorded is refused, every time.
func TestUsedCaptchas_FullAndRedisDownRefuses(t *testing.T) {
	t.Parallel()
	a, _, srv := newUsedCaptchas(t)
	a.SetLocalLimitForTest(1)
	srv.Close()
	if !a.Claim(t.Context(), "sig-a", time.Minute) {
		t.Fatal("first claim refused")
	}
	for range 2 {
		if a.Claim(t.Context(), "sig-b", time.Minute) {
			t.Fatal("an unrecorded signature was accepted")
		}
	}
	if a.Claim(t.Context(), "sig-a", time.Minute) {
		t.Fatal("replay accepted at the cap")
	}
}

// A full record refuses nothing while Redis records the signature.
func TestUsedCaptchas_FullAndRedisUpStillOnce(t *testing.T) {
	t.Parallel()
	a, _, _ := newUsedCaptchas(t)
	a.SetLocalLimitForTest(1)
	if !a.Claim(t.Context(), "sig-a", time.Minute) || !a.Claim(t.Context(), "sig-b", time.Minute) {
		t.Fatal("first claim refused while Redis records it")
	}
	if a.Claim(t.Context(), "sig-b", time.Minute) {
		t.Fatal("replay accepted")
	}
}

// Expired entries make room, the soonest to expire first whatever order they came in.
func TestUsedCaptchas_ExpiredEntriesMakeRoom(t *testing.T) {
	t.Parallel()
	a, _, srv := newUsedCaptchas(t)
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	a.SetClockForTest(func() time.Time { return now })
	a.SetLocalLimitForTest(2)
	srv.Close()
	if !a.Claim(t.Context(), "long", time.Hour) || !a.Claim(t.Context(), "short", time.Minute) {
		t.Fatal("first claims refused")
	}
	now = now.Add(2 * time.Minute)
	if !a.Claim(t.Context(), "next", time.Minute) {
		t.Fatal("an expired entry kept its place")
	}
	if a.Claim(t.Context(), "long", time.Hour) || a.Claim(t.Context(), "over", time.Minute) {
		t.Fatal("a live entry was dropped")
	}
}
