// Package httpanswer is the one place that decides what a successful write
// answers (ADR 0074): the resource exactly as the GET would answer this
// caller, only when the caller passes the GET's own gate, and never an error
// once the write has committed.
//
// Each module keeps its own error mapper and its own loader (the SAME loader
// its GET handler uses); this package carries only the rule, so the rule
// exists once and is tested once. It also carries the one RFC 9457 problem
// writer ([WriteProblem], [WriteJSON]): a new module answers its errors
// through it instead of copying the per-module writer again (review RG1-M8).
package httpanswer

import (
	"context"
	"log/slog"
	"net/http"
)

// Mutation describes one write's answer.
type Mutation[T any] struct { // arch-test:bare-any-generic — carries the response DTO; T is only marshalled.
	// Log receives the ERROR line when the committed write's follow-up read fails.
	Log *slog.Logger
	// What names the read in that log line ("read user after write").
	What string
	// Status is 200 for an update, 201 for a create.
	Status int
	// CreatedID is the id a create answers with ({"id": …}) when the caller may
	// not read the resource or the read fails. Unused for updates.
	CreatedID string
	// Err is the command's error; non-nil routes to MapErr and nothing else runs.
	Err error
	// MapErr writes the refusal for a failed command.
	MapErr func(w http.ResponseWriter, err error)
	// MayRead is the GET route's own gate (permission, self-or-permission, path
	// tenant permission). Nil means the GET has no gate beyond authentication.
	MayRead func(ctx context.Context) bool
	// Read is the loader the GET handler also uses: GET's query, projection
	// and field gates.
	Read func(ctx context.Context) (T, error)
	// Hidden reports a read error that is the GET's visibility rule working
	// (for example the 404 for a request the caller may not see), not a fault:
	// the answer is still the fallback, logged at INFO instead of ERROR.
	Hidden func(err error) bool
	// WriteJSON is the module's JSON writer.
	WriteJSON func(w http.ResponseWriter, status int, body any)
}

// Answer writes the response of a write. A failed command is mapped. A
// committed one answers Status with the GET-identical resource when the caller
// may read it; otherwise (and when the read fails after the commit) it answers
// 204, or for a create 201 with {"id": CreatedID}. A committed write is never
// reported as a failure: the client would retry it.
func Answer[T any](w http.ResponseWriter, r *http.Request, m Mutation[T]) { // arch-test:bare-any-generic — see Mutation.
	if m.Err != nil {
		m.MapErr(w, m.Err)
		return
	}
	ctx := r.Context()
	if m.MayRead != nil && !m.MayRead(ctx) {
		m.fallback(w)
		return
	}
	dto, err := m.Read(ctx)
	if err != nil {
		if m.Hidden != nil && m.Hidden(err) {
			m.Log.InfoContext(ctx, m.What+": not visible to the caller", "err", err)
		} else {
			m.Log.ErrorContext(ctx, m.What+" failed after the write committed", "err", err)
		}
		m.fallback(w)
		return
	}
	m.WriteJSON(w, m.Status, dto)
}

func (m Mutation[T]) fallback(w http.ResponseWriter) { // arch-test:bare-any-generic — see Mutation.
	if m.Status == http.StatusCreated {
		m.WriteJSON(w, http.StatusCreated, map[string]string{"id": m.CreatedID})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
