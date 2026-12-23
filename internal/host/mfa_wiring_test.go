package host_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/host"
)

// Review sec1 M1 / sec2 M-4: only development and test seal under a per-process key; every other
// environment without a keyring refuses to start.
func TestMfaSecretBox_EphemeralKeyOnlyInDevelopmentAndTest(t *testing.T) {
	t.Parallel()
	for _, env := range []string{config.EnvDevelopment, config.EnvTest} {
		cfg := config.Defaults()
		cfg.Env, cfg.Identity.MfaKeys = env, ""
		if _, err := host.MfaSecretBox(cfg); err != nil {
			t.Errorf("%s without keys: %v, want an ephemeral key", env, err)
		}
	}
	for _, env := range []string{config.EnvStaging, config.EnvProduction, "", "dev", "Production"} {
		cfg := config.Defaults()
		cfg.Env, cfg.Identity.MfaKeys = env, ""
		if _, err := host.MfaSecretBox(cfg); !errors.Is(err, config.ErrMissingMfaKeys) {
			t.Errorf("%q without keys: %v, want ErrMissingMfaKeys", env, err)
		}
	}
}

// Review sec2 M-3: the wiring reads the staff mode as config.Validate does, failing closed: only the
// exact word optional relaxes it.
func TestStaffMfaRequired_FailsClosed(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]bool{
		config.StaffMfaRequired: true, config.StaffMfaOptional: false, "": true, "Optional": true, "off": true,
	} {
		cfg := config.Defaults()
		cfg.Identity.StaffMfa = mode
		if got := host.StaffMfaRequired(cfg); got != want {
			t.Errorf("staffMfaRequired(%q) = %v, want %v", mode, got, want)
		}
	}
}
