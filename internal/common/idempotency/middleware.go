package idempotency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// CommandIDHeader is the wire-stable header name. Mirrors Stripe's
// Idempotency-Key but uses the LeadKart-canonical X-Command-Id form
// per `messaging.md`.
const CommandIDHeader = "X-Command-Id"

// ReplayHeader is set on responses returned from a cached record so
// the client can distinguish "fresh execution" from "cached replay".
const ReplayHeader = "X-Idempotent-Replay"

// DefaultTTL is the default idempotency window. 24 hours per Stripe
// canon — long enough to survive client retries across a partial
// outage, short enough that the storage doesn't bloat.
const DefaultTTL = 24 * time.Hour

// MaxBodyBytes caps the per-request body size the middleware will
// buffer for hashing. Per OWASP API4 (Unrestricted Resource
// Consumption): an unbounded io.ReadAll on the request body is a
// trivial soft-DoS vector — a 10 GiB upload is fully buffered into
// memory before any application logic runs. 1 MiB is the canonical
// Stripe / GitHub API ceiling for JSON-shaped POST/PUT/DELETE
// bodies. Routes that need larger bodies (file uploads) MUST opt
// out of the idempotency middleware OR negotiate a larger ceiling
// in a follow-up.
const MaxBodyBytes = 1 << 20 // 1 MiB

// Wire-stable error codes for the body shape.
const (
	errCodeInvalidCommandID = "idempotency.invalid_command_id"
	errCodeKeyReuse         = "idempotency.key_reuse"
	errCodeInProgress       = "idempotency.in_progress"
	errCodeRequired         = "idempotency.command_id_required"
	errCodeAlreadyApplied   = "idempotency.already_applied"
	errCodeSecondWrite      = "idempotency.second_write"
)

// CallerKeyer extracts the caller-scope identifier for idempotency
// records — Stripe's "scoped to API key" canon. Empty return forces a
// 400 idempotency.invalid_command_id (the middleware refuses to store
// records without a caller scope; otherwise tenant A could collide
// with tenant B's response cache).
//
// There is no default keyer: the caller scope is a security decision the
// composition root makes (cmd/api passes authn.IdempotencyCallerKeyer).
//
// A keyer may return [Ineligible] to say "idempotency does not apply to this
// request": the middleware then ignores X-Command-Id and stores nothing.
type CallerKeyer func(r *http.Request) string

// Ineligible is the scope a [CallerKeyer] returns for a request that must never
// be stored or replayed (credential exchanges, anonymous callers). It is not a
// valid scope string for any real caller, so it cannot collide with one.
const Ineligible = "\x00ineligible"

// replayableMethod reports whether idempotency applies to the method. A safe,
// read-only request (GET, HEAD, OPTIONS, TRACE) has no command to deduplicate
// and its answer must not be frozen; the header is ignored on it.
func replayableMethod(m string) bool {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return false
	}
	return true
}

// Middleware wraps next in idempotency handling per [CommandIDHeader].
//
// Behaviour:
//
//   - Header absent → call next directly (opt-in).
//   - Safe method (GET, HEAD, OPTIONS, TRACE) → header ignored, call next.
//   - Keyer says [Ineligible] (credential routes, anonymous callers) → header
//     ignored, nothing stored, call next.
//   - Header malformed (not a UUID) → 400 idempotency.invalid_command_id.
//   - Body over [MaxBodyBytes] → 413, never run, never stored (the body is the
//     [OversizeAnswer]'s when one answers for the request; see
//     [MiddlewareWithOversize]).
//   - Caller scope missing → 400 idempotency.invalid_command_id.
//   - Cached match → replay stored response with X-Idempotent-Replay: true.
//   - Cached mismatch (same key, different body hash) → 422
//     idempotency.key_reuse.
//   - First execution + 2xx response → cache verbatim (but see [WithReplayFields]).
//   - First execution + non-2xx → DO NOT cache (failures are transient
//     by default; client should be free to retry without seeing a
//     cached failure response).
//
// Per Stripe canon (https://stripe.com/blog/idempotency 2018):
// caching only successful responses lets transient failures (network,
// upstream timeout) be retried legitimately.
//
// `now` is the explicit time source — composition root wires `time.Now`;
// tests inject a fixed-instant closure for deterministic assertions.
// `ttl` is the per-record retention; 0 means [DefaultTTL].
// `keyer` extracts the per-caller scope; nil → [DefaultCallerKeyer].
//
// In-flight claim: two requests at once under one command id never both run in one process (flights.go). Across processes
// only the routes of [WithRequiredCommandID] are covered: their command key commits with the business transaction.
//
// `log` is required: a failed store write does not change the answer the caller
// gets, but it means the command cannot be replayed, so it is logged at ERROR.
func Middleware(store Store, now func() time.Time, ttl time.Duration, keyer CallerKeyer, log *slog.Logger) func(http.Handler) http.Handler {
	return MiddlewareWithOversize(store, now, ttl, keyer, log, nil)
}

// OversizeAnswer writes the 413 of a request whose body is over [MaxBodyBytes] and reports true,
// or reports false (writing nothing) to leave the middleware's generic answer. It names a route's
// own refusal code (the bulk import routes answer import_chunk_too_large); it cannot let the
// request through: an oversized body is never run and never stored.
type OversizeAnswer func(w http.ResponseWriter, r *http.Request) bool

// MiddlewareWithOversize is [Middleware] whose 413 for an oversized body is written by oversize
// when it answers for the request; nil, or a false answer, is the generic 413
// idempotency.invalid_command_id.
func MiddlewareWithOversize(store Store, now func() time.Time, ttl time.Duration, keyer CallerKeyer, log *slog.Logger, oversize OversizeAnswer,
	opts ...Option) func(http.Handler) http.Handler {
	cfg := settings{inFlightWait: DefaultInFlightWait}
	for _, o := range opts {
		o(&cfg)
	}
	running := newFlights()
	if store == nil {
		panic("idempotency: Middleware store required")
	}
	if now == nil {
		panic("idempotency: Middleware clock required")
	}
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if keyer == nil {
		panic("idempotency: Middleware keyer required")
	}
	if log == nil {
		panic("idempotency: Middleware logger required")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw := strings.TrimSpace(r.Header.Get(CommandIDHeader))
			required := cfg.required.Pattern(r) != ""
			if !replayableMethod(r.Method) || raw == "" && !required {
				// Opt-in: no header, no idempotency. Call through.
				next.ServeHTTP(w, r)
				return
			}
			callerID, scope, run := cfg.caller(r, keyer(r), required)
			if !run {
				next.ServeHTTP(w, r)
				return
			}
			key, ok := commandKey(w, raw, callerID)
			if !ok {
				return
			}

			// Read + hash the request body. Bounded by MaxBodyBytes
			// (OWASP API4 — http.MaxBytesReader returns a 413
			// Request Entity Too Large via its sentinel error so
			// the response shape stays correct). We always rebuild
			// r.Body afterwards so downstream handlers can decode it.
			r.Body = http.MaxBytesReader(w, r.Body, cfg.limitOf(r))
			body, err := io.ReadAll(r.Body)
			if err != nil {
				// MaxBytesReader's sentinel produces a 413 on the
				// underlying ResponseWriter as a side-effect of Read
				// — but only if WriteHeader hasn't been called. We
				// emit our own structured 413 either way so the
				// shape matches the rest of the API; the route never
				// runs. A route may own the body of an oversized one
				// (oversize).
				var tooLarge *http.MaxBytesError
				if errors.As(err, &tooLarge) && oversize != nil && oversize(w, r) {
					return
				}
				writeJSONError(w, http.StatusRequestEntityTooLarge, errCodeInvalidCommandID,
					"request body too large or unreadable")
				return
			}
			_ = r.Body.Close()
			r.Body = io.NopCloser(bytes.NewReader(body))
			bodyHash := sha256.Sum256(body)

			// Claim the command id: a request that finds it running waits for that one (never two answers for one id), then
			// reads what it stored; the claim is held until the answer is stored.
			fk := flightKey{caller: callerID, key: key}
			flt, ok := running.acquire(w, r, fk, bodyHash, cfg.inFlightWait)
			if !ok {
				return
			}
			defer running.release(fk, flt)

			if replayStored(w, r, store, callerID, key, bodyHash) {
				return
			}

			// First execution — capture the downstream response.
			rec2 := &recorder{
				ResponseWriter: w,
				header:         w.Header(),
				body:           &bytes.Buffer{},
				status:         http.StatusOK,
			}
			execute(rec2, r, next, store, log, scope, key)

			rec2.body = bytes.NewBuffer(cfg.replay.storable(r, rec2.body.Bytes()))
			storeAnswer(r.Context(), store, log, rec2, Record{
				CallerID: callerID,
				Key:      key,
				BodyHash: bodyHash,
			}, now(), ttl)
		})
	}
}

// caller answers the replay cache's caller ("" refuses the command) and, on a required route, the command
// scope; run is false for a request that goes through without idempotency.
func (s *settings) caller(r *http.Request, callerID string, required bool) (caller, scope string, run bool) {
	if !required {
		// Ineligible is not a command to replay: the header is ignored, even a malformed one.
		return callerID, "", callerID != Ineligible
	}
	scope, signedIn := s.commandScope(r)
	if !signedIn {
		return "", "", false // the route's own 401
	}
	if scope == "" || callerID == Ineligible {
		callerID = "" // a command of nobody would run unguarded
	}
	return callerID, scope, true
}

// commandKey reads the command id of a request that runs under one, or answers its 400.
func commandKey(w http.ResponseWriter, raw, callerID string) (uuid.UUID, bool) {
	refuse := func(code, message string) (uuid.UUID, bool) {
		writeJSONError(w, http.StatusBadRequest, code, message)
		return uuid.Nil, false
	}
	if raw == "" {
		return refuse(errCodeRequired, "this command moves money or stock and needs an X-Command-Id (UUID)")
	}
	key, err := uuid.Parse(raw)
	if err != nil {
		return refuse(errCodeInvalidCommandID, "X-Command-Id must be a UUID")
	}
	if callerID == "" {
		return refuse(errCodeInvalidCommandID, "X-Command-Id requires an authenticated caller scope")
	}
	if len(callerID) > MaxCallerIDLen {
		return refuse(errCodeInvalidCommandID, "caller scope too long")
	}
	return key, true
}

// storeTimeout bounds the write of a stored answer, which no longer follows the
// request's context.
const storeTimeout = 5 * time.Second

// storeAnswer stores a first execution's answer for replay. Only 2xx answers
// are stored: a failure is transient by default and must stay retryable. A
// failed write does not change the answer the caller already has, but it is
// logged: a retry of that command will run it again instead of replaying.
func storeAnswer(ctx context.Context, store Store, log *slog.Logger, answer *recorder, rec Record, now time.Time, ttl time.Duration) {
	if answer.status < 200 || answer.status >= 300 {
		return
	}
	rec.ResponseHeaders = map[string]string{}
	if contentType := answer.header.Get("Content-Type"); contentType != "" {
		rec.ResponseHeaders["Content-Type"] = contentType
	}
	// A 204 (or any body-less 2xx) leaves the buffer nil. The stored body must be
	// EMPTY, not NULL: the column is NOT NULL, so a nil body failed the write and
	// no body-less command was ever replayable.
	rec.ResponseBody = answer.body.Bytes()
	if rec.ResponseBody == nil {
		rec.ResponseBody = []byte{}
	}
	rec.ResponseStatus = answer.status
	rec.CreatedAt = now
	rec.ExpiresAt = now.Add(ttl)
	// The command has committed: the answer must be stored even if the caller has gone
	// (a disconnect cancels the request context), or the retry would run the command
	// again. So the write is detached from the request's cancellation, and bounded.
	putCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if err := store.Put(putCtx, rec); err != nil {
		log.ErrorContext(ctx, "idempotency: the answer could not be stored; a retry of this command will not be replayed",
			"command_id", rec.Key.String(), "status", answer.status, "err", err)
	}
}

// recorder wraps http.ResponseWriter to capture status + body for
// later cache write. Headers are written through to the underlying
// ResponseWriter at the same moment they're surfaced to the client —
// the recorder just snapshots what was set.
type recorder struct {
	http.ResponseWriter
	header http.Header
	body   *bytes.Buffer
	status int
	wrote  bool
}

func (r *recorder) WriteHeader(status int) {
	r.status = status
	r.wrote = true
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(b []byte) (int, error) {
	if !r.wrote {
		r.WriteHeader(http.StatusOK)
	}
	r.body.Write(b)
	return r.ResponseWriter.Write(b)
}

// writeJSONError emits a stable error shape for the middleware's own
// 400/422/500 responses. Mirrors the application-layer ErrorResponse
// shape in `internal/identity/ports/errcodes.go`; we redefine here to
// keep this package free of cross-cutting deps.
func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Error   string `json:"error"`
		Message string `json:"message,omitempty"`
	}{
		Error:   code,
		Message: message,
	})
}

// replayStored answers from the stored answer of this command id when there is one (true), and answers itself when the id
// was used with another body or the lookup failed (true). False: first execution.
func replayStored(w http.ResponseWriter, r *http.Request, store Store, callerID string, key uuid.UUID, bodyHash [32]byte) bool {
	rec, err := store.Get(r.Context(), callerID, key, bodyHash)
	switch {
	case errors.Is(err, ErrBodyMismatch):
		writeJSONError(w, http.StatusUnprocessableEntity, errCodeKeyReuse,
			"X-Command-Id was previously used with a different request body")
		return true
	case err != nil:
		writeJSONError(w, http.StatusInternalServerError, errCodeInvalidCommandID, "idempotency lookup failed")
		return true
	case rec.Key == uuid.Nil:
		return false
	}
	// Cached match — replay verbatim.
	for k, v := range rec.ResponseHeaders {
		w.Header().Set(k, v)
	}
	w.Header().Set(ReplayHeader, "true")
	w.WriteHeader(rec.ResponseStatus)
	_, _ = w.Write(rec.ResponseBody)
	return true
}
