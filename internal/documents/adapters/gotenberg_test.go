package adapters_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
)

// sentForm is what a stub renderer received.
type sentForm struct {
	path   string
	fields map[string]string
	files  []string
}

func stubRenderer(t *testing.T, status int, got chan<- sentForm) *adapters.Gotenberg {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts, err := r.MultipartReader()
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		sent := sentForm{path: r.URL.Path, fields: map[string]string{}}
		for part, err := parts.NextPart(); err == nil; part, err = parts.NextPart() {
			if name := part.FileName(); name != "" {
				sent.files = append(sent.files, name)
				continue
			}
			value, _ := io.ReadAll(part)
			sent.fields[part.FormName()] = string(value)
		}
		got <- sent
		w.WriteHeader(status)
		_, _ = w.Write([]byte("%PDF-stub"))
	}))
	t.Cleanup(srv.Close)
	return adapters.NewGotenberg(srv.URL, time.Minute, srv.Client())
}

func TestGotenberg_SendsA4AndMapsFailures(t *testing.T) {
	t.Parallel()
	page := printdoc.Page{
		Index: []byte("i"), Header: []byte("h"), Footer: []byte("f"),
		Styles: map[string][]byte{"a4.css": []byte("c")}, Images: map[string][]byte{"logo.png": []byte("l")},
	}
	got := make(chan sentForm, 1)

	pdf, err := stubRenderer(t, http.StatusOK, got).Convert(t.Context(), page)
	require.NoError(t, err)
	assert.Equal(t, "%PDF-stub", string(pdf))
	sent := <-got
	assert.Equal(t, "/forms/chromium/convert/html", sent.path)
	assert.Equal(t, "8.27", sent.fields["paperWidth"])
	assert.Equal(t, "11.69", sent.fields["paperHeight"])
	assert.Equal(t, []string{"index.html", "header.html", "footer.html", "a4.css", "logo.png"}, sent.files)

	_, err = stubRenderer(t, http.StatusServiceUnavailable, got).Convert(t.Context(), page)
	require.ErrorIs(t, err, printdoc.ErrRendererUnavailable)
	<-got

	_, err = stubRenderer(t, http.StatusBadRequest, got).Convert(t.Context(), page)
	require.Error(t, err)
	assert.NotErrorIs(t, err, printdoc.ErrRendererUnavailable)
	<-got
}

func TestGotenberg_TimeoutIsUnavailable(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(func() { close(release); srv.Close() })

	_, err := adapters.NewGotenberg(srv.URL, 20*time.Millisecond, srv.Client()).Merge(t.Context(), [][]byte{[]byte("a")})
	require.ErrorIs(t, err, printdoc.ErrRendererUnavailable)
}

func TestGotenberg_LandscapeSwapsThePaper(t *testing.T) {
	t.Parallel()
	got := make(chan sentForm, 1)
	_, err := stubRenderer(t, http.StatusOK, got).Convert(t.Context(), printdoc.Page{Orientation: printdoc.OrientationLandscape})
	require.NoError(t, err)
	sent := <-got
	assert.Equal(t, "11.69", sent.fields["paperWidth"])
	assert.Equal(t, "8.27", sent.fields["paperHeight"])
}

func TestGotenberg_MergeNamesFilesInOrder(t *testing.T) {
	t.Parallel()
	got := make(chan sentForm, 1)
	_, err := stubRenderer(t, http.StatusOK, got).Merge(t.Context(), [][]byte{[]byte("a"), []byte("b")})
	require.NoError(t, err)
	sent := <-got
	assert.Equal(t, "/forms/pdfengines/merge", sent.path)
	assert.Equal(t, []string{"001.pdf", "002.pdf"}, sent.files)
}

func TestUnconfiguredRenderer_IsUnavailable(t *testing.T) {
	t.Parallel()

	_, err := adapters.UnconfiguredRenderer{}.Convert(t.Context(), printdoc.Page{})
	require.ErrorIs(t, err, printdoc.ErrRendererUnavailable)
	_, err = adapters.UnconfiguredRenderer{}.Merge(t.Context(), nil)
	require.ErrorIs(t, err, printdoc.ErrRendererUnavailable)
}
