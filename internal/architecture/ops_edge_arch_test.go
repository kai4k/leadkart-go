package architecture_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The launch gate (docs/deploy/production-checklist.md L1) is a few lines of edge config that
// nothing in Go depends on, so a lost path would only show in a flood.
//
// arch-test:no-negative-fixture (presence check of fixed strings; scripts/ops/edge-test.sh proves the behaviour)
func TestArch_CaddyfileCoversTheLaunchGate(t *testing.T) {
	root := repoRoot(t)
	raw, err := os.ReadFile(filepath.Join(root, "docker", "caddy", "Caddyfile"))
	require.NoError(t, err)
	caddyfile := string(raw)
	for _, want := range []string{
		"path /signin /signin/verify /signin/setup",
		"path /must-change-password /settings/account/security* /api/v1/auth/change-password*",
		"log_skip @share",
		"events 60\n", "events 20\n", "events 50\n", "events 600\n", "ipv6_prefix 48",
		"reverse_proxy web:3000",
		":2020 {",
	} {
		assert.Contains(t, strings.ReplaceAll(caddyfile, "\r\n", "\n"), want)
	}
	assert.NotContains(t, caddyfile, "reverse_proxy api", "the api is reached only through the web app")

	raw, err = os.ReadFile(filepath.Join(root, "docker", "compose.prod.yml"))
	require.NoError(t, err)
	compose := string(raw)
	// The api believes X-Forwarded-For from exactly the web app's fixed address.
	assert.Contains(t, compose, "ipv4_address: 10.77.0.10")
	assert.Contains(t, compose, `LEADKART_HTTP__TRUSTED_PROXIES: "10.77.0.10/32"`)
}
