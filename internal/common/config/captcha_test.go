package config_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/config"
)

const strongCaptchaKey = "Zk9-captcha-key-41fJq0aLmN7pRs2TuVwXy8"

func TestConfig_SignInCaptchaModes(t *testing.T) {
	t.Parallel()
	if got := config.Defaults().Identity.SignInCaptcha; got != config.CaptchaOff {
		t.Fatalf("default = %q, want off", got)
	}
	cases := map[string]struct {
		mode, key string
		want      string // part of the error; empty = accepted
	}{
		"off, no key":          {config.CaptchaOff, "", ""},
		"off, strong key":      {config.CaptchaOff, strongCaptchaKey, ""},
		"required, strong key": {config.CaptchaRequired, strongCaptchaKey, ""},
		"required, no key":     {config.CaptchaRequired, "", "Identity.CaptchaKey"},
		"required, short key":  {config.CaptchaRequired, "short", "Identity.CaptchaKey"},
		"off, weak key":        {config.CaptchaOff, strings.Repeat("a", 40), "Identity.CaptchaKey"},
		"the JWT key again":    {config.CaptchaRequired, validJWTKey, "Identity.CaptchaKey"},
		"unknown mode":         {"optional", strongCaptchaKey, "Identity.SignInCaptcha"},
		"empty mode":           {"", strongCaptchaKey, "Identity.SignInCaptcha"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := validBaseConfig()
			c.Identity.SignInCaptcha, c.Identity.CaptchaKey = tc.mode, tc.key
			err := config.Validate(c)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("Validate: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("Validate = %v, want an error naming %s", err, tc.want)
			}
		})
	}
}

func TestConfig_SignInCaptchaRequiredWithoutAKeyIsNamed(t *testing.T) {
	t.Parallel()
	c := validBaseConfig()
	c.Identity.SignInCaptcha = config.CaptchaRequired
	if err := config.Validate(c); !errors.Is(err, config.ErrMissingCaptchaKey) {
		t.Fatalf("Validate = %v, want ErrMissingCaptchaKey", err)
	}
}

// Forty people behind one office address open the sign-in page together.
func TestConfig_CaptchaChallengeLimitFitsAnOffice(t *testing.T) {
	t.Parallel()
	if l := config.Defaults().RateLimit.CaptchaChallenge; l.Burst < 40 || l.PerMinute < 30 {
		t.Fatalf("captcha_challenge default = %+v", l)
	}
}

// The captcha key is its own secret, however the other one is written.
func TestConfig_CaptchaKeyIsNoOtherSecret(t *testing.T) {
	t.Parallel()
	const key = "Zk9-captcha-41fJq0aLmN7pRs2TuVwX" // 32 bytes, so it fits a keyring too
	b64 := base64.StdEncoding.EncodeToString([]byte(key))
	cases := map[string]func(c *config.AppConfig){
		"the lockout key in base64": func(c *config.AppConfig) { c.Identity.LockoutKey = b64 },
		"a previous JWT key": func(c *config.AppConfig) {
			c.JWT.PreviousKeys = []config.PreviousSigningKey{{KeyID: "old", SigningKey: key}}
		},
		"a previous JWT key in base64": func(c *config.AppConfig) {
			c.JWT.PreviousKeys = []config.PreviousSigningKey{{KeyID: "old", SigningKey: b64}}
		},
		"a cursor key": func(c *config.AppConfig) { c.Pagination.CursorKeys = "c1:" + b64 },
		"an MFA key":   func(c *config.AppConfig) { c.Identity.MfaKeys = "m1:" + b64 },
		"a second MFA key": func(c *config.AppConfig) {
			other := base64.StdEncoding.EncodeToString([]byte("Qw7-another-ring-key-9xYbN3mKpLs"))
			c.Identity.MfaKeys = "m1:" + other + ",m2:" + b64
		},
		"the object store secret": func(c *config.AppConfig) { c.ObjectStore.SecretAccessKey = key },
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := validBaseConfig()
			c.Identity.CaptchaKey = key
			set(&c)
			if err := config.Validate(c); err == nil || !strings.Contains(err.Error(), "Identity.CaptchaKey must differ") {
				t.Fatalf("Validate = %v, want the captcha key refused", err)
			}
		})
	}
}

// The base64 of another secret, used as the captcha key, is that secret again.
func TestConfig_CaptchaKeyInBase64OfAnotherSecretIsRefused(t *testing.T) {
	t.Parallel()
	c := validBaseConfig()
	c.Identity.CaptchaKey = base64.StdEncoding.EncodeToString([]byte(validJWTKey))
	if err := config.Validate(c); err == nil || !strings.Contains(err.Error(), "Identity.CaptchaKey must differ") {
		t.Fatalf("Validate = %v, want the captcha key refused", err)
	}
}
