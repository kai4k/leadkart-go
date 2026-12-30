package config_test

import (
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/config"
)

func TestConfig_DocumentsDefaults(t *testing.T) {
	t.Parallel()
	d := config.Defaults()
	if d.Documents.ShareLinkDefaultDays != 7 {
		t.Errorf("documents defaults %+v, want 7 days", d.Documents)
	}
	if got := (config.RouteLimit{PerMinute: 30, Burst: 10}); d.RateLimit.SharedDocument != got {
		t.Errorf("shared_document limit %+v, want %+v", d.RateLimit.SharedDocument, got)
	}
	for name, set := range map[string]func(*config.AppConfig){
		"documents.share_link_default_days": func(c *config.AppConfig) { c.Documents.ShareLinkDefaultDays = 31 },
		"RateLimit.shared_document":         func(c *config.AppConfig) { c.RateLimit.SharedDocument.Burst = 0 },
	} {
		c := validBaseConfig()
		set(&c)
		if err := config.Validate(c); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%v, want a refusal naming %s", err, name)
		}
	}
}

// arch-test:serial — uses t.Setenv (incompatible with t.Parallel)
func TestLoad_DocumentsFromEnv(t *testing.T) {
	setEnv(t, minRequired())
	t.Setenv("LEADKART_DOCUMENTS__SHARE_LINK_DEFAULT_DAYS", "3")
	t.Setenv("LEADKART_RATE_LIMIT__SHARED_DOCUMENT__BURST", "4")
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if (cfg.Documents != config.DocumentsConfig{ShareLinkDefaultDays: 3}) {
		t.Errorf("documents %+v", cfg.Documents)
	}
	if cfg.RateLimit.SharedDocument.Burst != 4 || cfg.RateLimit.SharedDocument.PerMinute != 30 {
		t.Errorf("shared_document %+v", cfg.RateLimit.SharedDocument)
	}
}
