//go:build integration

// arch-test:no-timeout-needed — newHTTPChainFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally.

// Wiring layer, not a journey: it reads the composition root's issuer. The digest rule itself is
// proved with the issuer (internal/identity/app/jwt/device_token_test.go); what only this test can
// see is that the wired issuer was handed the lockout key rather than the signing key.

package host_test

import (
	"encoding/base64"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
)

// The known browsers' digest is keyed by the lockout key the phantom counter uses, not by the JWT signing
// secret (review M2): an issuer under another signing secret and the same lockout key digests alike, and one
// under another lockout key does not.
func TestWiring_KnownBrowser_TheDigestIsKeyedByTheLockoutKeyNotTheSigningKey(t *testing.T) {
	t.Parallel()
	lockout := []byte("0123456789abcdef0123456789abcdef")
	_, wiring := hosttest.NewHTTPChainFixture(t, func(c *config.AppConfig) {
		c.Identity.LockoutKey = base64.StdEncoding.EncodeToString(lockout)
	})
	id, err := jwt.NewDeviceID()
	if err != nil {
		t.Fatal(err)
	}
	other, err := jwt.NewIssuer(jwt.SigningKey{KeyID: "rotated", Secret: []byte("fedcba9876543210fedcba9876543210")}, nil, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	other.UseDeviceDigestKey(lockout)
	if wiring.Issuer.DeviceDigest(id) != other.DeviceDigest(id) {
		t.Fatal("the wired digest is not keyed by the lockout key")
	}
	other.UseDeviceDigestKey([]byte("another-lockout-key-0123456789!!"))
	if wiring.Issuer.DeviceDigest(id) == other.DeviceDigest(id) {
		t.Fatal("the wired digest ignores the lockout key")
	}
}
