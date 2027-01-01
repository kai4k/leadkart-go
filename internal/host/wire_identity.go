// wire_identity.go — the Identity module built by internal/identity/service from the host's
// infrastructure and the neighbours only the host can see.

package host

import (
	crand "crypto/rand"
	"fmt"
	"log/slog"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/host/listregistry"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
	"github.com/leadkart/leadkart-go/internal/identity/service"
	platformquery "github.com/leadkart/leadkart-go/internal/platform/app/query"
)

// IdentityWiring is the Identity module's wiring plus the janitor the host runs beside the server.
type IdentityWiring struct {
	service.Wiring
	// Janitor writes the impersonation ends the process notices itself (review AUD N2-4); main runs it
	// with the server.
	Janitor *ImpersonationJanitor
}

// WireIdentity builds the Identity module over the host's dependencies.
func WireIdentity(deps Deps, cfg config.AppConfig) (IdentityWiring, error) {
	lockoutKey, fromSigningKey, err := pseudonymSecret(cfg)
	if err != nil {
		return IdentityWiring{}, err
	}
	if fromSigningKey {
		slog.Warn("LEADKART_IDENTITY__LOCKOUT_KEY is not set: the phantom lockout key is derived from the JWT signing key, so a signing-key rotation resets the phantom counters while real accounts stay locked (a short 423-vs-401 oracle). Required in production.")
	}
	mfaBox, err := MfaSecretBox(cfg)
	if err != nil {
		return IdentityWiring{}, err
	}
	w, err := service.New(service.Deps{
		Log:  slog.Default(),
		Pool: deps.Pool, Tx: deps.Tx, Now: deps.Now, Cache: deps.Cache, Config: cfg,
		SavedViewLists: savedViewLists, LockoutKey: lockoutKey, MfaBox: mfaBox, MfaRequired: StaffMfaRequired(cfg),
	})
	if err != nil {
		return IdentityWiring{}, fmt.Errorf("identity: %w", err)
	}
	return IdentityWiring{Wiring: w, Janitor: NewImpersonationJanitor(w.Impersonation, w.ImpersonationEnder, slog.Default())}, nil
}

// MfaSecretBox builds the MFA keyring box (config Identity.MfaKeys, the front key seals). Production
// requires the keyring (config.Validate); only development and test may run with an empty one, which gets a random key of this process,
// with a WARN: every factor enrolled under it is unreadable after a restart.
func MfaSecretBox(cfg config.AppConfig) (*adapters.MfaSecretBox, error) {
	ring, err := cfg.Identity.MfaKeyring()
	if err != nil {
		return nil, err
	}
	keys := make([]adapters.MfaKey, len(ring))
	for i, k := range ring {
		keys[i] = adapters.MfaKey{ID: k.ID, Secret: k.Key}
	}
	if len(keys) == 0 {
		if !config.EphemeralMfaKeyAllowed(cfg.Env) {
			return nil, config.ErrMissingMfaKeys
		}
		slog.Warn("LEADKART_IDENTITY__MFA_KEYS is not set: second factors are sealed under a random key of this process and are lost at restart. Required in production.")
		key := make([]byte, 32)
		if _, err := crand.Read(key); err != nil {
			return nil, fmt.Errorf("mfa: ephemeral key: %w", err)
		}
		keys = []adapters.MfaKey{{ID: "ephemeral", Secret: key}}
	}
	box, err := adapters.NewMfaSecretBox(keys)
	if err != nil {
		return nil, fmt.Errorf("mfa secret box: %w", err)
	}
	return box, nil
}

// StaffMfaRequired reads the staff MFA mode failing closed (review sec2 M-3): only the exact value
// "optional" relaxes it; an empty or unknown value is required, never optional.
func StaffMfaRequired(cfg config.AppConfig) bool {
	return cfg.Identity.StaffMfa != config.StaffMfaOptional
}

// savedViewLists is the closed set of lists a saved view may name, each with what its views may hold.
// It is read per call: the lists are sealed after the modules are wired.
func savedViewLists() (savedview.Lists, error) {
	keys, err := listregistry.SavedViewKeys()
	if err != nil {
		return nil, fmt.Errorf("saved view lists: %w", err)
	}
	lists := make(savedview.Lists, len(keys))
	for key, k := range keys {
		url := make(map[string]savedview.ValueAccepter, len(k.URL))
		for name, kind := range k.URL {
			url[name] = kind
		}
		lists[key] = savedview.List{URL: url, PageKeys: k.Page, Sorts: k.Sorts, Alertable: key == platformquery.MarketplaceLeadsListKey}
	}
	return lists, nil
}
