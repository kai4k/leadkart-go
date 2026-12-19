package idempotency

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/routematch"
)

// replayFields are the routes whose answer holds a secret: only the named fields of their body
// are stored.
type replayFields struct {
	routes routematch.Matcher
	keep   map[string][]string
}

// WithReplayFields is for a route whose 2xx body holds a secret (a link token, a bearer token):
// of its JSON object only the named top-level fields are stored, so the secret is never written
// and a replay answers the same status without it. Keys are ServeMux patterns ("POST /a/{id}/b").
// An answer that is no JSON object is stored as {}.
func WithReplayFields(routes map[string][]string) Option {
	return func(s *settings) {
		s.replay = replayFields{routes: routematch.New(slices.Collect(maps.Keys(routes))), keep: routes}
	}
}

// storable is the part of body that may be stored for r's route.
func (f replayFields) storable(r *http.Request, body []byte) []byte {
	if f.keep == nil {
		return body
	}
	keep, secret := f.keep[f.routes.Pattern(r)]
	if !secret {
		return body
	}
	var answer map[string]json.RawMessage
	out := map[string]json.RawMessage{}
	if err := json.Unmarshal(body, &answer); err == nil {
		for _, name := range keep {
			if v, ok := answer[name]; ok {
				out[name] = v
			}
		}
	}
	// a map of valid raw messages always marshals
	stored, err := json.Marshal(out)
	if err != nil {
		return []byte("{}")
	}
	return stored
}
