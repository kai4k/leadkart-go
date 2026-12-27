package cache_test

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/leadkart/leadkart-go/internal/common/cache"
)

// L2-only facades are shared by every replica: a value read before an eviction is never
// written back after it, and a read that starts after the eviction never joins the older one.
func TestFacade_OmitL1_AReadOvertakenByAnEvictionIsNotCached(t *testing.T) {
	t.Parallel()
	for name, sameReplica := range map[string]bool{"another replica evicts": false, "the same replica evicts": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := miniredis.RunT(t)
			var source atomic.Value
			source.Store("old")
			reading, release := make(chan struct{}), make(chan struct{})
			var reads atomic.Int64
			replica := func() *cache.Facade[string, string] {
				cli := redis.NewClient(&redis.Options{Addr: store.Addr()})
				t.Cleanup(func() { _ = cli.Close() })
				hc, err := cache.New(cache.Config{L2: cli, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(hc.Close)
				return cache.NewFacade(hc, "test", func(k string) cache.Key { return cache.PlatformKey("test", "lease", k) },
					func(context.Context, string) (string, error) {
						v := source.Load().(string)
						if reads.Add(1) == 1 {
							close(reading)
							<-release
						}
						return v, nil
					}, cache.WithOmitL1())
			}
			reader := replica()
			writer := reader
			if !sameReplica {
				writer = replica()
			}
			first := make(chan string)
			go func() {
				v, err := reader.Get(t.Context(), "p")
				if err != nil {
					t.Error(err)
				}
				first <- v
			}()
			<-reading
			source.Store("new")
			if err := writer.Invalidate(t.Context(), "p"); err != nil {
				t.Fatal(err)
			}
			if sameReplica {
				// Joining the older read would block here until the test times out.
				if v, err := reader.Get(t.Context(), "p"); err != nil || v != "new" {
					t.Fatalf("a read after the eviction = %q, %v, want new", v, err)
				}
			}
			close(release)
			<-first
			for range 2 {
				if v, err := writer.Get(t.Context(), "p"); err != nil || v != "new" {
					t.Fatalf("after the overtaken read finished = %q, %v, want new", v, err)
				}
			}
		})
	}
}

func TestFacade_OmitL1_AnUnreadableEntryIsReplaced(t *testing.T) {
	t.Parallel()
	store := miniredis.RunT(t)
	cli := redis.NewClient(&redis.Options{Addr: store.Addr()})
	t.Cleanup(func() { _ = cli.Close() })
	hc, err := cache.New(cache.Config{L2: cli, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hc.Close)
	key := func(k string) cache.Key { return cache.PlatformKey("test", "lease", k) }
	var reads atomic.Int64
	f := cache.NewFacade(hc, "test", key, func(context.Context, string) (string, error) {
		reads.Add(1)
		return "new", nil
	}, cache.WithOmitL1())
	if err := store.Set(key("p").String(), "\xff not an entry"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if v, err := f.Get(t.Context(), "p"); err != nil || v != "new" {
			t.Fatalf("Get = %q, %v, want new", v, err)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("the source was read %d times, want 1: the unreadable entry stayed", n)
	}
}
