//go:build integration

package hosttest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/host"
)

// newTestHybridCache spins an in-process miniredis + wires the
// LeadKart [cache.HybridCache] against it. Lets cmd/api integration
// tests exercise the same composition root [wireIdentity] uses in
// production (HybridCache + SecurityStampCache + Validator) without
// needing a real Redis container.
func NewTestHybridCache(t *testing.T) *cache.HybridCache {
	t.Helper()
	store := miniredis.RunT(t)
	cli := redis.NewClient(&redis.Options{Addr: store.Addr()})
	t.Cleanup(func() { _ = cli.Close() })
	hc, err := cache.New(cache.Config{
		L1MaxItems: 1000,
		L2:         cli,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(hc.Close)
	return hc
}

// depsOf is the host dependencies a fixture wires one module with: the pool and the clock, no cache
// and no logger. A nil clock is the real one: the Orders constructors refuse a nil one.
func DepsOf(pool *pgxpool.Pool, now func() time.Time) host.HostDeps {
	if now == nil {
		now = time.Now
	}
	return host.NewHostDeps(pool, nil, nil, now)
}

type HttpResp struct {
	Status int
	Body   []byte
	// header is the response header (set by the fixture helpers that go through doWithHeaders).
	Header http.Header
}

func PostJSON(t *testing.T, url string, body interface{}) HttpResp {
	t.Helper()
	buf := &bytes.Buffer{}
	if err := json.NewEncoder(buf).Encode(body); err != nil {
		t.Fatalf("encode body: %v", err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, buf)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return HttpResp{Status: resp.StatusCode, Body: respBody}
}

// startWiredPostgresForHTTP gives the test its own database, a copy of the migrated template on the
// binary's one Postgres server, and answers a pool of the non-superuser application role: the
// privileges production gets, with nothing shared with another test.
func StartWiredPostgresForHTTP(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()

	db := apiDB.Database(t)
	pool, err := pgxpool.New(ctx, db.AppDSN)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)
	OwnerDSNs.Store(pool, db.OwnerDSN)
	return pool
}

// ownerDSNs maps a fixture's application pool to the owner connection string of its database,
// for the few proofs that must change the schema itself (a trigger that makes one statement
// fail on purpose). The application role cannot do that, and nothing else should.
var OwnerDSNs sync.Map
