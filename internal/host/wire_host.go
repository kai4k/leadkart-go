// wire_host.go — what every module's wiring shares (hostDeps) and the host's own request budgets.

package host

import (
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
	inventoryports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
)

// hostDeps is what the host hands every module's wiring (wire_<module>.go): the one pool and its
// transactor, the clock, the logger and the hybrid cache. A module's wiring takes what it needs from
// here, so a lane that needs one more of them changes its own wire file, not main.
type HostDeps struct {
	Pool  *pgxpool.Pool
	Tx    *pg.Transactor
	Now   func() time.Time
	Log   *slog.Logger
	Cache *cache.HybridCache
	// HeldRows is every per-row import kind's HeldRowReader, bound to the imports module's inbox.
	HeldRows bridges.HeldRows
}

// newHostDeps builds the host dependencies over one pool: its transactor is the one every module's
// repositories join (a transactor holds nothing but the pool).
func NewHostDeps(pool *pgxpool.Pool, hybridCache *cache.HybridCache, log *slog.Logger, now func() time.Time) HostDeps {
	tx := pg.NewTransactor(pool)
	return HostDeps{Pool: pool, Tx: tx, Now: now, Log: log, Cache: hybridCache, HeldRows: bridges.NewHeldRows(tx)}
}

// newProductionHierarchyReader is the one construction of the tree reader the running API uses: slog's
// default logger and the global OpenTelemetry meter (identity/adapters ReportingTreePG, ADR 0076). The
// work-item scope resolves through it; it passes through inactive members (N-3) and is cycle- and
// depth-guarded (N-2).
func NewProductionHierarchyReader(tx *pg.Transactor) *identityadapters.ReportingTreePG {
	return identityadapters.NewReportingTreePG(tx, slog.Default(), otel.Meter(identityadapters.ReportingTreeMeterName))
}

// tokenLimitedRoutes are the credential routes whose handler limits them per person, and no
// per-address limiter counts: refresh per session (the family its token belongs to), and the
// company choice per person (the verified company-choice token names them; ADR 0079). See
// [newTokenAttemptLimiters]. The company switch is not one of them: it is signed in, so the
// global limiter keys it by member, and its handler spends the company_choice budget on top
// (review T7 M2).
var TokenLimitedRoutes = []string{
	"POST /api/v1/auth/refresh",
	"POST /api/v1/auth/login/companies",
	"POST /api/v1/auth/login/company",
}

// accountLimitKeyLabel domain-separates the sign-in limit's account stand-ins from the
// phantom counter's under the same server secret.
const accountLimitKeyLabel = "leadkart/rate-limit/account/v1"

// pseudonymSecret is the server secret of the email stand-ins (ADR 0068 D12): the
// phantom failed-login rows and the account key of the sign-in limit. It is
// LEADKART_IDENTITY__LOCKOUT_KEY; outside production an unset key falls back to the
// JWT signing key (fromSigningKey reports it; production requires the dedicated key).
func pseudonymSecret(cfg config.AppConfig) (secret []byte, fromSigningKey bool, err error) {
	key, err := cfg.Identity.LockoutKeyBytes()
	if err != nil {
		return nil, false, err
	}
	if key != nil {
		return key, false, nil
	}
	return []byte(cfg.JWT.SigningKey), true, nil
}

// argonClientContext names the caller (the forwarded client, IPv6 per /64) in the
// request context: the refresh grace replay binds a consumed token to it
// (argon2.ClientFrom). The Argon2 gate does NOT bound work by it any more; it bounds
// work per person (owner decision 2026-11-29, ADR 0068 D12 note).
func ArgonClientContext(trusted []netip.Prefix) httpmw.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(argon2.WithClient(r.Context(), httpmw.ClientKey(r, trusted))))
		})
	}
}

// routeRateLimits maps the per-route, per-address settings onto the exact "METHOD /path"
// patterns the host registers (TestRouteRateLimits_KeysAreRegisteredRoutes pins
// each key to a real route, so a renamed path cannot silently lose its limit).
// The credential routes are not here: they are limited per person
// ([accountRateLimits], [tokenLimitedRoutes]), and the admin password reset per
// acting person in its handler ([tokenAttemptLimiters]).
func RouteRateLimits(rl config.RateLimitConfig) httpmw.RouteRateLimits {
	return httpmw.RouteRateLimits{
		"POST /api/v1/tenants":                                         perSecond(rl.TenantRegistration),
		"GET /api/v1/auth/login/challenges":                            perSecond(rl.CaptchaChallenge),
		"GET " + documentsports.SharedDocumentsPath + "{shareTokenId}": perSecond(rl.SharedDocument),
	}
}

// replayFields are the routes whose answer carries a secret that is shown once: the idempotency
// store keeps only the named fields, so a replay answers without it (route_ratelimit_test
// resolves each key to a registered route).
//
// Two mechanisms keep a secret out of the store, pick by what a retry needs. A route whose replay
// is still useful without the secret (it names what was created, so a retry creates nothing twice)
// goes here and is declared anyOf in the spec. A credential exchange or a command whose whole
// answer is the secret (auth, temporary passwords) is not replayed at all: the caller keyer
// answers idempotency.Ineligible (authn.IdempotencyCallerKeyer).
func ReplayFields() map[string][]string {
	return map[string][]string{
		"POST /api/v1/documents/{kindId}/{sourceId}/share-links": {"id"},
		"POST /api/v1/platform/impersonation/sessions":           {"session_id"},
	}
}

// tokenAttemptLimiters are the per-session (per-person key) refresh budget and the
// per-acting-person admin password-reset, email-change, add-member (ADR 0078) and bulk-activation
// (ADR 0079) budgets the handlers spend, and the per-person company-choice budget (ADR 0079) the
// two company-choice routes and the company switch share, and the per-COMPANY bulk import budget every
// bulk route spends (one instance, shared by every kind).
type tokenAttemptLimiters struct {
	refresh, adminPasswordReset, emailChange, createUser, userActivation, companyChoice, bulkImport *httpmw.KeyedLimiter
}

func newTokenAttemptLimiters(rl config.RateLimitConfig) tokenAttemptLimiters {
	defaults := config.Defaults().RateLimit
	orDefault := func(l, d config.RouteLimit) config.RouteLimit {
		if l.Burst == 0 { // partial test configs; Validate guarantees it in production
			return d
		}
		return l
	}
	return tokenAttemptLimiters{
		refresh:            httpmw.NewKeyedLimiter(perSecond(orDefault(rl.Refresh, defaults.Refresh))),
		adminPasswordReset: httpmw.NewKeyedLimiter(perSecond(orDefault(rl.AdminPasswordReset, defaults.AdminPasswordReset))),
		emailChange:        httpmw.NewKeyedLimiter(perSecond(orDefault(rl.EmailChange, defaults.EmailChange))),
		createUser:         httpmw.NewKeyedLimiter(perSecond(orDefault(rl.CreateUser, defaults.CreateUser))),
		userActivation:     httpmw.NewKeyedLimiter(perSecond(orDefault(rl.UserActivation, defaults.UserActivation))),
		companyChoice:      httpmw.NewKeyedLimiter(perSecond(orDefault(rl.CompanyChoice, defaults.CompanyChoice))),
		bulkImport:         httpmw.NewKeyedLimiter(perSecond(orDefault(rl.BulkImport, defaults.BulkImport))),
	}
}

// accountRateLimits are the per-person buckets of the credential routes whose body
// names an account by email (owner decision 2026-11-29, ADR 0068 D11 addendum 2): one
// limit per person from every address together, and no per-address limit.
func AccountRateLimits(rl config.RateLimitConfig) httpmw.AccountRateLimits {
	return httpmw.AccountRateLimits{
		"POST /api/v1/auth/login": perSecond(rl.Login),
	}
}

func perSecond(l config.RouteLimit) httpmw.LimiterConfig {
	return httpmw.LimiterConfig{RatePerSecond: l.PerMinute / 60, Burst: l.Burst}
}

// bulkRoutes are the bulk import routes every module's ports serve (design 2026-12-12 §4.9), composed
// once for the idempotency middleware's oversize answer. Every module that lands a workbook kind is
// listed, so a new kind's route joins its own module's BulkRoutes and AddBulkRoutes (its ports), never
// this list or a table in common; TestBulkRoutes_AreExactlyTheRoutesTheModulesServe holds the two equal.
func BulkRoutes() []bulkimporthttp.Route {
	return slices.Concat(identityports.BulkRoutes(), purchaseports.BulkRoutes(), inventoryports.BulkRoutes(), ordersports.BulkRoutes(), crmports.BulkRoutes(), platformports.BulkRoutes())
}
