package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/config"
)

// A valid production object store and renderer; the secret is a random test value.
func withDocuments(c *config.AppConfig) {
	c.ObjectStore = config.ObjectStoreConfig{
		Endpoint:        "s3.ap-south-1.amazonaws.com",
		Region:          "ap-south-1",
		Bucket:          "leadkart-documents",
		ExportsBucket:   "leadkart-exports",
		AccessKeyID:     "AKIAEXAMPLE7Q2M",
		SecretAccessKey: "xT7vLp2QnR9sKw4ZyA1Eb6Jd0HfGm3Ui5OcWnTqV",
		UseTLS:          true,
		RetentionYears:  8,
	}
	c.Documents.GotenbergURL = "http://gotenberg:3000"
}

// Documents are statutory records (ADR 0091): staging and production refuse to start without an
// object store that keeps them, over TLS, for at least eight years, and without the renderer.
func TestConfig_ObjectStoreRequiredInProduction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		set  func(*config.AppConfig)
		want string
	}{
		{"no endpoint", func(c *config.AppConfig) { c.ObjectStore.Endpoint = "" }, "object_store.endpoint"},
		{"no region", func(c *config.AppConfig) { c.ObjectStore.Region = " " }, "object_store.region"},
		{"no bucket", func(c *config.AppConfig) { c.ObjectStore.Bucket = "" }, "object_store.bucket"},
		{"no exports bucket", func(c *config.AppConfig) { c.ObjectStore.ExportsBucket = "" }, "object_store.exports_bucket"},
		{"exports in the documents bucket", func(c *config.AppConfig) { c.ObjectStore.ExportsBucket = c.ObjectStore.Bucket }, "object_store.exports_bucket"},
		{"no access key", func(c *config.AppConfig) { c.ObjectStore.AccessKeyID = "" }, "object_store.access_key_id"},
		{"no secret key", func(c *config.AppConfig) { c.ObjectStore.SecretAccessKey = "" }, "object_store.secret_access_key"},
		{"plain http", func(c *config.AppConfig) { c.ObjectStore.UseTLS = false }, "object_store.use_tls"},
		{"seven years", func(c *config.AppConfig) { c.ObjectStore.RetentionYears = 7 }, "object_store.retention_years"},
		{"no renderer", func(c *config.AppConfig) { c.Documents.GotenbergURL = "" }, "documents.gotenberg_url"},
		{"placeholder secret", func(c *config.AppConfig) { c.ObjectStore.SecretAccessKey = "change_me_change_me" }, "ObjectStore.SecretAccessKey"},
	} {
		c := prodConfig()
		tc.set(&c)
		for binary, validate := range map[string]func(config.AppConfig) error{"api": config.Validate, "worker": config.ValidateWorker} {
			if err := validate(c); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s, %s: %v, want a refusal naming %s", binary, tc.name, err, tc.want)
			}
		}
	}
	if err := config.Validate(prodConfig()); err != nil {
		t.Fatalf("a valid production config: %v", err)
	}
	if err := config.Validate(validBaseConfig()); err != nil {
		t.Fatalf("development without an object store: %v", err)
	}
}

func TestConfig_DocumentsDefaults(t *testing.T) {
	t.Parallel()
	d := config.Defaults()
	if d.Documents.RenderTimeout != 20*time.Second || d.Documents.ShareLinkDefaultDays != 7 {
		t.Errorf("documents defaults %+v, want 20s and 7 days", d.Documents)
	}
	if got := (config.RouteLimit{PerMinute: 30, Burst: 10}); d.RateLimit.SharedDocument != got {
		t.Errorf("shared_document limit %+v, want %+v", d.RateLimit.SharedDocument, got)
	}
	for name, set := range map[string]func(*config.AppConfig){
		"documents.render_timeout":          func(c *config.AppConfig) { c.Documents.RenderTimeout = 0 },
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
func TestLoad_ObjectStoreAndDocumentsFromEnv(t *testing.T) {
	setEnv(t, minRequired())
	for k, v := range map[string]string{
		"LEADKART_OBJECT_STORE__ENDPOINT":             "localhost:9000",
		"LEADKART_OBJECT_STORE__REGION":               "ap-south-1",
		"LEADKART_OBJECT_STORE__BUCKET":               "leadkart-dev",
		"LEADKART_OBJECT_STORE__EXPORTS_BUCKET":       "leadkart-dev-exports",
		"LEADKART_OBJECT_STORE__ACCESS_KEY_ID":        "key",
		"LEADKART_OBJECT_STORE__SECRET_ACCESS_KEY":    "secret-key",
		"LEADKART_OBJECT_STORE__USE_TLS":              "true",
		"LEADKART_OBJECT_STORE__RETENTION_YEARS":      "9",
		"LEADKART_DOCUMENTS__GOTENBERG_URL":           "http://gotenberg:3000",
		"LEADKART_DOCUMENTS__RENDER_TIMEOUT":          "5s",
		"LEADKART_DOCUMENTS__SHARE_LINK_DEFAULT_DAYS": "3",
		"LEADKART_RATE_LIMIT__SHARED_DOCUMENT__BURST": "4",
	} {
		t.Setenv(k, v)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := config.ObjectStoreConfig{
		Endpoint: "localhost:9000", Region: "ap-south-1", Bucket: "leadkart-dev", ExportsBucket: "leadkart-dev-exports",
		AccessKeyID: "key", SecretAccessKey: "secret-key", UseTLS: true, RetentionYears: 9,
	}
	if cfg.ObjectStore != want {
		t.Errorf("object store %+v, want %+v", cfg.ObjectStore, want)
	}
	if (cfg.Documents != config.DocumentsConfig{GotenbergURL: "http://gotenberg:3000", RenderTimeout: 5 * time.Second, ShareLinkDefaultDays: 3}) {
		t.Errorf("documents %+v", cfg.Documents)
	}
	if cfg.RateLimit.SharedDocument.Burst != 4 || cfg.RateLimit.SharedDocument.PerMinute != 30 {
		t.Errorf("shared_document %+v", cfg.RateLimit.SharedDocument)
	}
}
