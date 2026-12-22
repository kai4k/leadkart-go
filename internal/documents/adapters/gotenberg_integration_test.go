//go:build integration

// SQL-CONTRACT COVERAGE for this file: none — the adapter under test speaks HTTP to the renderer.
//
// arch-test:no-timeout-needed — the adapter bounds every call itself.
//
// arch-test:no-synctest — a real container on the real clock.

package adapters_test

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	"github.com/leadkart/leadkart-go/internal/documents/adapters/render/templates"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
)

// gotenbergImage is the image docker/compose.yml pins.
const gotenbergImage = "gotenberg/gotenberg:8-chromium@sha256:a03fb9f9a7db6e1ff9b798137f3d9f60601ded73fe626b10fa72c920360b0efd"

func startGotenberg(t *testing.T) *adapters.Gotenberg {
	t.Helper()
	container, err := testcontainers.Run(t.Context(), gotenbergImage,
		testcontainers.WithCmd("gotenberg", "--chromium-disable-javascript=true",
			`--chromium-allow-list=^file:///tmp/.*`, "--api-timeout=30s"),
		testcontainers.WithExposedPorts("3000/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/health").WithPort("3000/tcp").WithStartupTimeout(time.Minute)))
	testcontainers.CleanupContainer(t, container)
	require.NoError(t, err)
	endpoint, err := container.PortEndpoint(t.Context(), "3000/tcp", "http")
	require.NoError(t, err)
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
