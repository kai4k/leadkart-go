package command

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
)

// reportUnreadableHash reports a login whose stored password hash cannot be parsed
// ([argon2.ErrFormat]): corrupted data or a foreign format, which no password can match and only
// an operator (or a password reset) can fix. The caller answers as for a wrong password. The line
// names the login and never carries the hash.
func reportUnreadableHash(ctx context.Context, log *slog.Logger, id memberid.ID) {
	if log != nil {
		log.ErrorContext(ctx, "identity: a stored password hash cannot be read", "membership_id", id.String())
	}
	counter, err := otel.Meter("leadkart/identity").Int64Counter("leadkart.identity.unreadable_password_hashes",
		metric.WithDescription("Password checks that failed because the stored hash cannot be parsed."))
	if err == nil {
		counter.Add(ctx, 1)
	}
}

// WithLogger returns the handler reporting server faults to log.
func (h LoginHandler) WithLogger(log *slog.Logger) LoginHandler {
	h.log = log
	return h
}

// WithLogger returns the handler reporting server faults to log.
func (h ChangePasswordHandler) WithLogger(log *slog.Logger) ChangePasswordHandler {
	h.log = log
	return h
}
