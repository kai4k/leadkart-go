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
