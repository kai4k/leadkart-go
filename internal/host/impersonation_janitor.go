// impersonation_janitor.go — ends the impersonation sessions that expired (review AUD N2-4, ADR 0087):
// every interval it lists them and ends each through the ender, which takes the session out and
// writes identity.impersonation_ended.v1 in one transaction (review sec1 I3). The request gate ends a
// dead operator's session through the same ender, at once; nothing is queued in process.
package host

import (
	"context"
	"log/slog"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
)

// ImpersonationJanitorInterval is how often the janitor ends the expired sessions.
const ImpersonationJanitorInterval = 30 * time.Second

// impersonationEnder ends a session and writes its end event in one transaction
// (command.ImpersonationEnder); ended=false when it was no longer live.
type impersonationEnder interface {
	End(ctx context.Context, id string, why impersonation.EndReason) (ended bool, err error)
}

// ImpersonationJanitor is one goroutine (serve), started with the API server and stopped with it.
type ImpersonationJanitor struct {
	store    impersonation.Store
	ender    impersonationEnder
	log      *slog.Logger
	interval time.Duration
}

// NewImpersonationJanitor wires the janitor.
func NewImpersonationJanitor(store impersonation.Store, ender impersonationEnder, log *slog.Logger) *ImpersonationJanitor {
	if store == nil || ender == nil || log == nil {
		panic("main: newImpersonationJanitor store, ender and log required")
	}
	return &ImpersonationJanitor{store: store, ender: ender, log: log, interval: ImpersonationJanitorInterval}
}

// serve ends the expired sessions every interval until ctx is done.
func (j *ImpersonationJanitor) serve(ctx context.Context) {
	ticker := time.NewTicker(j.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			j.tick(ctx)
		}
	}
}

// tick ends each expired session, reason expired. The end is atomic: a session an END, the gate or
// another replica ended first is not ended twice. It stops between ends once ctx is done, so a down
// database cannot hold shutdown one stalled end after another (review AUD N3-2); a session it could not
// end stays expired in the store (no token of it is accepted) and the next tick retries it.
func (j *ImpersonationJanitor) tick(ctx context.Context) {
	expired, err := j.store.ListExpired(ctx)
	if err != nil {
		j.log.ErrorContext(ctx, "impersonation janitor: list expired sessions", "err", err)
		return
	}
	for _, s := range expired {
		if ctx.Err() != nil {
			return
		}
		if _, err := j.ender.End(ctx, string(s.ID()), impersonation.EndExpired); err != nil {
			j.log.ErrorContext(ctx, "impersonation janitor: session not ended", "session_id", s.ID(), "err", err)
		}
	}
}
