package cache_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/cache"
)

func TestKey(t *testing.T) {
	t.Parallel()
	if got := cache.TenantKey("app", "caps", "acme", "m=1").String(); got != "app:caps:t=acme:m=1" {
		t.Errorf("tenant key = %q", got)
	}
	if got := cache.PlatformKey("app", "stats", "w=7d").String(); got != "app:stats:w=7d" {
		t.Errorf("platform key = %q", got)
	}
	defer func() {
		if recover() == nil {
			t.Error("a tenant key with no tenant was built")
		}
	}()
	cache.TenantKey("app", "caps", "")
}
