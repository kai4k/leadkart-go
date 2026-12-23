//go:build integration

package host_test

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/host"
)

// freeAddr is a loopback address nothing listens on: the port httptest just released.
func freeAddr() string {
	s := httptest.NewServer(http.NotFoundHandler())
	defer s.Close()
	return strings.TrimPrefix(s.URL, "http://")
}

// TestRun_BootsServesAndShutsDownCleanly is the smoke test of the binary's entrypoint: cmd/api/main
// is one call to host.Run, so this boots exactly what ships (config, pool, privileges check, Redis,
// every module's wiring, both listeners) against a migrated database, proves the admin /ready and the
// public listener answer, and that cancelling the context stops it with no error.
//
// arch-test:serial — t.Setenv: Run reads its whole configuration from the process environment.
func TestRun_BootsServesAndShutsDownCleanly(t *testing.T) {
	// arch-test:no-synctest — real Postgres, Redis and sockets; a fake clock cannot drive them.
	api, admin := freeAddr(), freeAddr()
	for k, v := range map[string]string{
		"LEADKART_POSTGRES__DSN":    pgtest.Shared().Database(t).AppDSN,
		"LEADKART_REDIS__ADDR":      miniredis.RunT(t).Addr(),
		"LEADKART_JWT__KEY_ID":      "k1",
		"LEADKART_JWT__SIGNING_KEY": rand.Text() + rand.Text(),
		"LEADKART_LISTEN__API":      api,
		"LEADKART_LISTEN__ADMIN":    admin,
	} {
		t.Setenv(k, v)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- host.Run(ctx, os.Stderr, nil) }()

	get := func(url string) (int, error) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		return resp.StatusCode, nil
	}
	tick, give := time.NewTicker(100*time.Millisecond), time.After(60*time.Second)
	defer tick.Stop()
	for ready := false; !ready; {
		select {
		case err := <-done:
			t.Fatalf("Run returned before it was ready: %v", err)
		case <-give:
			t.Fatal("admin /ready never answered 200")
		case <-tick.C:
			code, err := get("http://" + admin + "/ready")
			ready = err == nil && code == http.StatusOK
		}
	}

	// The public listener serves the real chain: an unknown path is a 404 from the mux, not a refused connection.
	if code, err := get("http://" + api + "/api/v1/no-such-route"); err != nil || code != http.StatusNotFound {
		t.Errorf("public listener: code %d err %v; want 404", code, err)
	}
	// Probes never ride the public listener.
	if code, err := get("http://" + api + "/ready"); err != nil || code != http.StatusNotFound {
		t.Errorf("/ready on the public listener: code %d err %v; want 404", code, err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("shutdown: %v", err)
		}
	case <-time.After(45 * time.Second):
		t.Fatal("Run did not stop after its context was cancelled")
	}
}
