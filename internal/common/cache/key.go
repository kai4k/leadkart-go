package cache

import (
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Key names one cache entry. It is built only by [TenantKey] and [PlatformKey], so every entry says whose data it
// holds: one company's, or the platform's own. A key that says neither does not compile.
type Key struct{ s string }

// String is the Redis key.
func (k Key) String() string { return k.s }

// TenantKey is a key of one company's data: "<namespace>:<entity>:t=<tenantID>[:part…]". An empty tenantID panics:
// such a key would be shared by every caller that lost its company.
func TenantKey(namespace, entity string, tenantID tenancy.ID, parts ...string) Key {
	if tenantID == "" {
		panic("cache: TenantKey with no tenant")
	}
	return PlatformKey(namespace, entity, append([]string{"t=" + tenantID.String()}, parts...)...)
}

// PlatformKey is a key of data no company owns (a person, a platform view): "<namespace>:<entity>[:part…]".
func PlatformKey(namespace, entity string, parts ...string) Key {
	return Key{strings.Join(append([]string{namespace, entity}, parts...), ":")}
}
