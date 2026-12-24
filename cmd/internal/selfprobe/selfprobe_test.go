package selfprobe_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/leadkart/leadkart-go/cmd/internal/selfprobe"
)

// arch-test:serial — t.Setenv: Healthcheck reads the admin address from the process environment.
func TestHealthcheck_ReportsTheAdminListenersAliveAnswer(t *testing.T) {
	// arch-test:no-synctest — a real loopback socket; a fake clock cannot drive it.
	for _, tc := range []struct {
		name    string
		status  int
		wantErr bool
	}{
		{"200 is healthy", http.StatusOK, false},
		{"non-200 is unhealthy", http.StatusServiceUnavailable, true},
	} {
		t.Run(tc.name, func(t *testing.T) { // arch-test:serial — t.Setenv
			var path string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path = r.URL.Path
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()
			u, _ := url.Parse(srv.URL)
			t.Setenv("LEADKART_LISTEN__ADMIN", u.Port()) // the bare-port shorthand is accepted too
			if err := selfprobe.Healthcheck(); (err != nil) != tc.wantErr {
				t.Errorf("Healthcheck() = %v, wantErr %v", err, tc.wantErr)
			}
			if path != "/alive" {
				t.Errorf("probed %q, want /alive", path)
			}
		})
	}

	t.Run("a host:port address is probed on its port", func(t *testing.T) { // arch-test:serial — t.Setenv
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		defer srv.Close()
		u, _ := url.Parse(srv.URL)
		t.Setenv("LEADKART_LISTEN__ADMIN", u.Host)
		if err := selfprobe.Healthcheck(); err != nil {
			t.Errorf("Healthcheck() = %v, want nil", err)
		}
	})

	t.Run("unreachable is unhealthy", func(t *testing.T) { // arch-test:serial — t.Setenv
		srv := httptest.NewServer(http.NotFoundHandler())
		u, _ := url.Parse(srv.URL)
		srv.Close() // the port is now free: nothing answers
		t.Setenv("LEADKART_LISTEN__ADMIN", ":"+u.Port())
		if err := selfprobe.Healthcheck(); err == nil {
			t.Error("Healthcheck() = nil against a closed port, want an error")
		}
	})
}
