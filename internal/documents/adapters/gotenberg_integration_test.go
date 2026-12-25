//go:build integration

// SQL-CONTRACT COVERAGE for this file: none — the adapter under test speaks HTTP to the renderer.
//
// arch-test:no-timeout-needed — the adapter bounds every call itself.
//
// arch-test:no-synctest — a real renderer on the real clock.

package adapters_test

import (
	"bytes"
	"cmp"
	"image"
	"image/png"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	"github.com/leadkart/leadkart-go/internal/documents/adapters/render/templates"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
)

// startGotenberg connects to the permanent test renderer (lk-testgotenberg, docker/compose.testdb.yml) and
// fails t when it is not running. LK_TEST_GOTENBERG_URL moves it.
func startGotenberg(t *testing.T) *adapters.Gotenberg {
	t.Helper()
	endpoint := cmp.Or(os.Getenv("LK_TEST_GOTENBERG_URL"), "http://127.0.0.1:3100")
	at, err := url.Parse(endpoint)
	require.NoError(t, err)
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", at.Host)
	require.NoError(t, err, "test renderer at %s is unreachable, run `task testdb:up`", endpoint)
	require.NoError(t, conn.Close())
	return adapters.NewGotenberg(endpoint, time.Minute, adapters.NewRendererClient())
}

func TestGotenberg_ConvertAndMerge(t *testing.T) {
	t.Parallel()
	g := startGotenberg(t)
	index, err := os.ReadFile(filepath.Join("render", "testdata", "golden", "kit-sample.html"))
	require.NoError(t, err)
	css, err := templates.FS.ReadFile("a4.css")
	require.NoError(t, err)
	var picture bytes.Buffer
	require.NoError(t, png.Encode(&picture, image.NewGray(image.Rect(0, 0, 40, 40))))

	pdf, err := g.Convert(t.Context(), printdoc.Page{
		Index:  index,
		Header: []byte("<html><body>header</body></html>"), Footer: []byte("<html><body>footer</body></html>"),
		Styles: map[string][]byte{"a4.css": css},
		Images: map[string][]byte{"logo.png": picture.Bytes(), "signature.png": picture.Bytes(), "upi-qr.png": picture.Bytes()},
	})
	require.NoError(t, err)
	require.True(t, bytes.HasPrefix(pdf, []byte("%PDF-")))
	box := regexp.MustCompile(`/MediaBox \[0 0 ([0-9.]+) ([0-9.]+)\]`).FindSubmatch(pdf)
	require.NotNil(t, box, "no MediaBox")
	width, err := strconv.ParseFloat(string(box[1]), 64)
	require.NoError(t, err)
	assert.InDelta(t, 595.3, width, 1.5, "A4 portrait width in points")

	merged, err := g.Merge(t.Context(), [][]byte{pdf, pdf})
	require.NoError(t, err)
	pages := regexp.MustCompile(`/Type\s*/Page\b`)
	assert.Len(t, pages.FindAll(merged, -1), 2*len(pages.FindAll(pdf, -1)))
	assert.NotEmpty(t, pages.FindAll(pdf, -1))
	if dir := os.Getenv("LK_KEEP_PDF_DIR"); dir != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "kit-sample.pdf"), pdf, 0o600))
	}
}
