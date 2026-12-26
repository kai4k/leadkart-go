package idempotency

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

const alreadyAppliedMessage = "this command has already been saved, in full or in part; check the records before entering it again"

// WithRequiredCommandID names the routes ("METHOD /a/{name}/b") that move money or stock. A signed-in
// caller must send X-Command-Id on them, and the command key commits with the business transaction
// ([pg.CommandClaim]), so a repeat books nothing and answers 409 idempotency.already_applied, on any
// instance and after the replay cache has expired.
func WithRequiredCommandID(patterns []string) Option {
	m := NewRouteMatcher(patterns)
	return func(s *settings) { s.required = m }
}

// execute runs the handler, and that of a required route under its command key.
func execute(w http.ResponseWriter, r *http.Request, next http.Handler, required bool, store Store, log *slog.Logger, callerID string, key uuid.UUID) {
	if !required {
		next.ServeHTTP(w, r)
		return
	}
	committed := func() bool {
		done, err := store.Committed(context.WithoutCancel(r.Context()), callerID, key)
		if err != nil {
			log.ErrorContext(r.Context(), "idempotency: command key lookup failed", "command_id", key.String(), "err", err)
		}
		return done
	}
	// A lookup failure falls through: the commit still refuses a repeat.
	if committed() {
		writeJSONError(w, http.StatusConflict, errCodeAlreadyApplied, alreadyAppliedMessage)
		return
	}
	claim := &pg.CommandClaim{Caller: callerID, ID: key}
	guard := &repeatGuard{ResponseWriter: w, claim: claim, committed: committed}
	next.ServeHTTP(guard, r.WithContext(pg.WithCommandClaim(r.Context(), claim)))
	if !guard.wrote && claim.Repeated() {
		guard.WriteHeader(http.StatusOK)
	}
}

// repeatGuard turns the handler's answer into the 409 when another request booked the command:
// either the commit was refused, or the handler failed on what that request had already written.
type repeatGuard struct {
	http.ResponseWriter
	claim           *pg.CommandClaim
	committed       func() bool
	wrote, replaced bool
}

func (g *repeatGuard) WriteHeader(status int) {
	if g.wrote {
		return
	}
	g.wrote = true
	if g.claim.Repeated() || status >= http.StatusMultipleChoices && !g.claim.Held() && g.committed() {
		g.replaced = true
		writeJSONError(g.ResponseWriter, http.StatusConflict, errCodeAlreadyApplied, alreadyAppliedMessage)
		return
	}
	g.ResponseWriter.WriteHeader(status)
}

func (g *repeatGuard) Write(b []byte) (int, error) {
	if !g.wrote {
		g.WriteHeader(http.StatusOK)
	}
	if g.replaced {
		return len(b), nil
	}
	return g.ResponseWriter.Write(b)
}
