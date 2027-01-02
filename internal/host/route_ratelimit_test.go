package host_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/leadkart/leadkart-go/internal/common/config"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Every per-route limit must sit on a pattern the identity module really
// registers: a path rename would otherwise drop its limit without any failure.
func TestRouteRateLimits_KeysAreRegisteredRoutes(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	ports.AddRoutes(mux, hosttest.SilentLogger(), app.Application{}, hosttest.NoVerifier{}, hosttest.NoStamp{})
	documentsports.AddRoutes(mux, hosttest.SilentLogger(), documentsapp.Application{}, hosttest.NoVerifier{}, hosttest.NoStamp{})
	crmports.AddRoutes(mux, hosttest.SilentLogger(), crmapp.Application{}, hosttest.NoVerifier{}, hosttest.NoStamp{}, nil, nil)
	registered := func(key string) {
		t.Helper()
		method, path, _ := strings.Cut(key, " ")
		path = strings.NewReplacer("{", "", "}", "").Replace(path)
		req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
		if _, pattern := mux.Handler(req); pattern != key {
			t.Errorf("limit key %q resolves to registered pattern %q", key, pattern)
		}
	}
	limits := host.RouteRateLimits(config.Defaults().RateLimit)
	if len(limits) != 5 {
		t.Fatalf("%d per-address route limits, want 5 (tenant registration, shared documents, captcha challenge, the web form read and submit)", len(limits))
	}
	for key, cfg := range limits {
		if cfg.RatePerSecond <= 0 || cfg.Burst <= 0 {
			t.Errorf("%s: non-positive limit %+v", key, cfg)
		}
		registered(key)
	}
	// The credential routes are limited per person and never per address (owner
	// decision 2026-11-29): sign-in in the chain by the account its body names,
	// refresh by its handler.
	accounts := host.AccountRateLimits(config.Defaults().RateLimit)
	if len(accounts) != 1 {
		t.Fatalf("%d account limits, want 1 (login)", len(accounts))
	}
	personLimited := append([]string{}, host.TokenLimitedRoutes...)
	for key := range accounts {
		personLimited = append(personLimited, key)
	}
	for _, key := range personLimited {
		registered(key)
		if _, ok := limits[key]; ok {
			t.Errorf("credential route %s has a per-address limit", key)
		}
	}
	// login, refresh and the two company-choice routes (ADR 0079)
	if len(personLimited) != 4 {
		t.Fatalf("%d person-limited routes, want 4", len(personLimited))
	}
	// Review T7 M2: the company switch is signed in, so the global limiter keys it by member (no
	// NAT reason to exempt it) and still counts a flood of bad tokens by address; its handler
	// spends the person's company_choice budget on top.
	if slices.Contains(personLimited, "POST /api/v1/auth/company-switches") {
		t.Error("the company switch is exempt from the per-address limiters, want it under the global limiter")
	}
}

// The config package cannot import the identity domain, so its floor for the sign-in
// burst is pinned here to the lockout it must reach.
func TestMinLoginBurst_IsTheLockoutThresholdPlusTwo(t *testing.T) {
	t.Parallel()
	if config.MinLoginBurst != person.MaxFailedLogins+2 {
		t.Fatalf("config.MinLoginBurst = %d, want person.MaxFailedLogins + 2 = %d", config.MinLoginBurst, person.MaxFailedLogins+2)
	}
}

// The refill floor of the sign-in bucket is the time the lockout holds an account (the
// lock's length, not its counting window): pinned here for the same reason.
func TestLoginLockoutDuration_IsTheLockoutsLength(t *testing.T) {
	t.Parallel()
	if config.LoginLockoutDuration != person.LockoutDuration {
		t.Fatalf("config.LoginLockoutDuration = %v, want person.LockoutDuration = %v", config.LoginLockoutDuration, person.LockoutDuration)
	}
}

// Every route that keeps a secret out of the idempotency store must be registered: a path rename
// would otherwise store the secret again. Asked of the whole tree main serves, so a secret route of
// any module is covered.
func TestReplayFields_KeysAreRegisteredRoutes(t *testing.T) {
	t.Parallel()
	_, routes := hosttest.FullAuditedServer(t, &hosttest.SyncWriterFake{})
	for key := range host.ReplayFields() {
		method, path, _ := strings.Cut(key, " ")
		path = strings.NewReplacer("{", "", "}", "").Replace(path)
		req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
		if pattern := host.RouteFunc(routes)(req); pattern != key {
			t.Errorf("replay key %q resolves to registered pattern %q", key, pattern)
		}
	}
}

// The spec says what a replay of those routes answers: the 201 is anyOf the full body and one of
// exactly the stored fields, and names the header that tells them apart.
func TestReplayFields_SpecDeclaresTheReplayBody(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "api", "openapi.yaml"))
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	type schema struct {
		Ref        string               `yaml:"$ref"`
		Required   []string             `yaml:"required"`
		Properties map[string]yaml.Node `yaml:"properties"`
		AnyOf      []struct {
			Ref string `yaml:"$ref"`
		} `yaml:"anyOf"` //nolint:tagliatelle // the OpenAPI keyword
	}
	var doc struct {
		Paths map[string]struct {
			Post struct {
				Responses map[string]struct {
					Headers map[string]yaml.Node `yaml:"headers"`
					Content map[string]struct {
						Schema schema `yaml:"schema"`
					} `yaml:"content"`
				} `yaml:"responses"`
			} `yaml:"post"`
		} `yaml:"paths"`
		Components struct {
			Schemas map[string]yaml.Node `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse openapi.yaml: %v", err)
	}
	for key, kept := range host.ReplayFields() {
		_, path, _ := strings.Cut(key, " ")
		created := doc.Paths[path].Post.Responses["201"]
		if _, ok := created.Headers["X-Idempotent-Replay"]; !ok {
			t.Errorf("%s: the 201 names no X-Idempotent-Replay header", key)
		}
		declared := false
		for _, branch := range created.Content["application/json"].Schema.AnyOf {
			var s schema
			node := doc.Components.Schemas[strings.TrimPrefix(branch.Ref, "#/components/schemas/")]
			if err := node.Decode(&s); err != nil {
				t.Fatalf("%s: %s: %v", key, branch.Ref, err)
			}
			want := slices.Sorted(slices.Values(kept))
			declared = declared || (slices.Equal(slices.Sorted(slices.Values(s.Required)), want) &&
				slices.Equal(slices.Sorted(maps.Keys(s.Properties)), want))
		}
		if !declared {
			t.Errorf("%s: the 201 has no anyOf branch of exactly %v, what a replay answers", key, kept)
		}
	}
}

// A share link's token is shown once: a replay of its create names the link and nothing more.
func TestReplayFields_AShareLinkTokenIsNotStored(t *testing.T) {
	t.Parallel()
	got := host.ReplayFields()["POST /api/v1/documents/{kindId}/{sourceId}/share-links"]
	if !slices.Equal(got, []string{"id"}) {
		t.Fatalf("stored fields = %v, want [id]", got)
	}
}
