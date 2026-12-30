package service

import (
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
)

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

func perSecond(l config.RouteLimit) httpmw.LimiterConfig {
	return httpmw.LimiterConfig{RatePerSecond: l.PerMinute / 60, Burst: l.Burst}
}
