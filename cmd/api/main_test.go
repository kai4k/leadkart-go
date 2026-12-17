package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/leadkart/leadkart-go/cmd/internal/listregistry"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/obs"
	companysettingsapp "github.com/leadkart/leadkart-go/internal/companysettings/app"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	dispatchapp "github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	notificationsapp "github.com/leadkart/leadkart-go/internal/notifications/app"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	platformapp "github.com/leadkart/leadkart-go/internal/platform/app"
	tasksapp "github.com/leadkart/leadkart-go/internal/tasks/app"
)

// silentLogger discards log output so test runs stay quiet.
func silentLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestPublicServer_DoesNotMountHealth pins the v0.2 contract: probes
// (/alive, /ready, /health) live on the admin listener exclusively.
// A request to /health on the public mux returns 404.
func TestPublicServer_DoesNotMountHealth(t *testing.T) {
	t.Parallel()
	srv := newServer(silentLogger(), app.Application{}, platformapp.Application{}, inventoryapp.Application{}, crmapp.Application{}, tasksapp.Application{}, dispatchapp.Application{}, ordersapp.Application{}, notificationsapp.Application{}, companysettingsapp.Application{}, nil, nil)
	for _, path := range []string{"/alive", "/ready", "/health"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("public %s: got %d want 404 (probes belong on admin)", path, rec.Code)
			}
		})
	}
}

// TestAdminServer_MountsHealthEndpoints verifies the admin port
// surfaces the three-endpoint health split per obs.Health.
func TestAdminServer_MountsHealthEndpoints(t *testing.T) {
	t.Parallel()
	health := obs.NewHealth(nil, 0)
	adminSrv := obs.NewAdminServer(":0", health)
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/alive", 200},
		{"/ready", 200},
		{"/health", 200},
	} {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, nil)
			adminSrv.Handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("admin %s: got %d want %d", tc.path, rec.Code, tc.want)
			}
		})
	}
}

// TestAdminServer_ServesPprof — pprof index reachable on admin port.
func TestAdminServer_ServesPprof(t *testing.T) {
	t.Parallel()
	adminSrv := obs.NewAdminServer(":0", nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/pprof/", nil)
	adminSrv.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/debug/pprof/: got %d want 200", rec.Code)
	}
}

// Round 4 (ADR 00NN §4): building the server seals every registered list spec before it serves, so a
// list handler parses only through its sealed instance. Every spec every module's ListSpecs answers,
// and every web-only one, is sealed afterwards.
func TestPublicServer_SealsEveryListSpec(t *testing.T) {
	t.Parallel()
	if srv := newServer(silentLogger(), app.Application{}, platformapp.Application{}, inventoryapp.Application{}, crmapp.Application{}, tasksapp.Application{}, dispatchapp.Application{}, ordersapp.Application{}, notificationsapp.Application{}, companysettingsapp.Application{}, nil, nil); srv == nil {
		t.Fatal("newServer answered no handler")
	}
	specs := listregistry.All()
	if len(specs) == 0 {
		t.Fatal("the registry lists nothing: nothing to prove sealed")
	}
	for _, s := range specs {
		if err := listquery.Sealed(s); err != nil {
			t.Errorf("after newServer: %v", err)
		}
	}
}
