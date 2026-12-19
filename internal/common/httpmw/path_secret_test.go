package httpmw_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/httpmw"
)

func TestHidePathSecret(t *testing.T) {
	t.Parallel()
	const prefix = "/api/v1/shared/"
	for name, tc := range map[string]struct{ target, path, secret string }{
		"the secret":            {prefix + "s3cr3t", prefix + "redacted", "s3cr3t"},
		"trailing slash":        {prefix + "s3cr3t/", prefix + "redacted", "s3cr3t/"},
		"more segments":         {prefix + "s3cr3t/more", prefix + "redacted", "s3cr3t/more"},
		"encoded slash":         {prefix + "s3c%2Fr3t", prefix + "redacted", "s3c/r3t"},
		"doubled slash":         {prefix + "/s3cr3t", prefix + "redacted", "/s3cr3t"},
		"unclean before prefix": {"/api//v1/shared/s3cr3t", prefix + "redacted", "s3cr3t"},
		"query is left":         {prefix + "s3cr3t?x=1", prefix + "redacted", "s3cr3t"},
		"no secret":             {prefix, prefix, ""},
		"another route":         {"/api/v1/things/s3cr3t", "/api/v1/things/s3cr3t", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var path, uri, secret string
			h := httpmw.HidePathSecret(prefix)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				path, uri, secret = r.URL.Path, r.URL.RequestURI()+" "+r.RequestURI, httpmw.PathSecret(r, "token")
			}))

			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.target, nil))

			require.Equal(t, tc.path, path)
			assert.Equal(t, tc.secret, secret)
			if tc.secret != "" {
				assert.NotContains(t, uri, "s3c")
			}
		})
	}
}

// Without the middleware the secret is the route's own path value.
func TestPathSecret_WithoutTheMiddlewareIsThePathValue(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x/abc", nil)
	r.SetPathValue("token", "abc")
	assert.Equal(t, "abc", httpmw.PathSecret(r, "token"))
}
