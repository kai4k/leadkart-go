//go:build integration

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
)

// Every builder must have each query it calls wired in the worker's own composition: a missing one
// panics only when a member asks for that file. A refusal (a report that needs a filter) is fine.
func TestExportBuilders_NoneLacksAQueryInTheWorker(t *testing.T) {
	t.Parallel()
	base, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	log := slog.New(slog.DiscardHandler)
	rc := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	t.Cleanup(func() { _ = rc.Close() })
	hc, err := cache.New(cache.Config{L1MaxItems: 100, L2: rc, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hc.Close)
	pool, err := pg.NewPool(base, pgtest.Shared().Database(t).AppDSN, pg.PoolConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	builders, err := exportBuilders(newHostDeps(pool, hc, log, time.Now))
	if err != nil {
		t.Fatal(err)
	}
	unbuilt := exportRoutes(t)
	for _, b := range builders {
		delete(unbuilt, b.Route)
	}
	for route, file := range unbuilt {
		t.Errorf("%s asks for an export at %q, which has no builder: the file is never written", file, route)
	}
	tid := "0190a000-0000-7000-8000-000000000001"
	claims := &tokenclaims.Claims{TenantID: tid, MembershipID: "0190a000-0000-7000-8000-000000000002", IsSuperUser: true}
	ctx := authn.ActingAs(tenancy.WithID(base, tenancy.ID(tid)), claims)
	// the second ask also names what the GST returns and ITC-04 files need
	asks := []url.Values{{}, {"from": {"2027-01-01"}, "to": {"2027-01-31"}, "table": {"4"}}}
	for _, b := range builders {
		claims.Permissions = b.Permissions
		for _, ask := range asks {
			for _, format := range []tablehttp.Format{tablehttp.FormatCSV, tablehttp.FormatXLSX} {
				if panicked := panicOf(func() { _, _ = b.Build(ctx, format, ask, io.Discard) }); panicked != "" {
					t.Errorf("%s (%s) %v with %q panicked: %s", b.Name, b.Route, format, ask.Encode(), panicked)
				}
			}
		}
	}
}

// exportRoutes are the routes a module registers to ask for a file, by the file declaring each.
func exportRoutes(t *testing.T) map[string]string {
	t.Helper()
	declared := regexp.MustCompile(`"(POST /api/v1/[^"]*export[^"]*)"`)
	files, err := filepath.Glob("../../internal/*/ports/*.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]string{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range declared.FindAllSubmatch(src, -1) {
			// a route naming one record answers with the file itself: nothing is queued to build
			if strings.Contains(string(m[1]), "{") {
				continue
			}
			routes[string(m[1])] = file
		}
	}
	if len(routes) == 0 {
		t.Fatal("no export route found: the scan looks in the wrong place")
	}
	return routes
}

func panicOf(f func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = fmt.Sprint(r)
		}
	}()
	f()
	return ""
}
