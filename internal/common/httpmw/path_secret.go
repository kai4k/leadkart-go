package httpmw

import (
	"context"
	"net/http"
	"path"
	"strings"
)

// redacted stands in a path for the secret taken out of it.
const redacted = "redacted"

type pathSecretCtxKey struct{}

// HidePathSecret takes the secret that follows prefix out of the request's path, so that no log line,
// span or metric written further in can carry it; the handler reads it with [PathSecret]. It goes
// outside every middleware that reads the path, tracing included. Everything after prefix counts as
// the secret, so a mistyped path does not leave part of it behind.
func HidePathSecret(prefix string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			secret, ok := strings.CutPrefix(r.URL.Path, prefix)
			if !ok {
				secret, ok = strings.CutPrefix(path.Clean(r.URL.Path), prefix)
			}
			if !ok || secret == "" {
				next.ServeHTTP(w, r)
				return
			}
			clean := r.Clone(context.WithValue(r.Context(), pathSecretCtxKey{}, secret))
			clean.URL.Path, clean.URL.RawPath = prefix+redacted, ""
			clean.RequestURI = clean.URL.RequestURI()
			next.ServeHTTP(w, clean)
		})
	}
}

// PathSecret answers the secret [HidePathSecret] took out of r's path, and the route's path value of
// name when it did not run.
func PathSecret(r *http.Request, name string) string {
	if secret, ok := r.Context().Value(pathSecretCtxKey{}).(string); ok {
		return secret
	}
	return r.PathValue(name)
}
