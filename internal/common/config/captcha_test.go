package config_test

import (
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
