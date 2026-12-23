package hosttest

import (
	"errors"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
)

// ChainVerifier verifies tokens from a fixed token-to-claims map.
type ChainVerifier map[string]*jwt.Claims

// Verify returns the claims for the token.
func (v ChainVerifier) Verify(token string) (*jwt.Claims, error) {
	if c, ok := v[token]; ok {
		return c, nil
	}
	return nil, errors.New("bad token")
}

// ChainClaims builds claims for a tenant and person.
func ChainClaims(tenant, person string) *jwt.Claims {
	c := &jwt.Claims{TenantID: tenant, MembershipID: person + "-m"}
	c.Subject = person
	return c
}

// ChainConfig is the production configuration with a server secret, which the
// sign-in limit's account key derives from.
func ChainConfig(trusted string) config.AppConfig {
	cfg := config.Defaults()
	cfg.HTTP.TrustedProxies = trusted
	cfg.JWT = config.JWTConfig{KeyID: "test-k1", SigningKey: "0123456789abcdef0123456789abcdef"}
	return cfg
}
