// Package adapters holds the documents module's outbound implementations (ADR 0091).
package adapters

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
)

// maxPDFBytes caps what is read back from the renderer.
const maxPDFBytes = 32 << 20

// Gotenberg prints pages with the Gotenberg sidecar.
type Gotenberg struct {
	baseURL string
	timeout time.Duration
	client  *http.Client
}

var _ app.PDFRenderer = (*Gotenberg)(nil)

// NewRendererClient is the client the sidecar is called with: a new connection per call, so a
// restarted sidecar never leaves a dead one pooled.
func NewRendererClient() *http.Client {
	return &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
}

// NewGotenberg wires the adapter; timeout bounds each call.
func NewGotenberg(baseURL string, timeout time.Duration, client *http.Client) *Gotenberg {
	if baseURL == "" || timeout <= 0 || client == nil {
		panic("adapters: NewGotenberg base url, timeout and client required")
	}
	return &Gotenberg{baseURL: strings.TrimRight(baseURL, "/"), timeout: timeout, client: client}
}

type formFile struct {
	name string
	body []byte
}

// The sheet is A4 in inches, with room for the running header and footer.
const (
	a4Width  = "8.27"
	a4Height = "11.69"
)

// Convert prints one page.
func (g *Gotenberg) Convert(ctx context.Context, p printdoc.Page) ([]byte, error) {
	width, height := a4Width, a4Height
	if p.Orientation == printdoc.OrientationLandscape {
		width, height = a4Height, a4Width
	}
	fields := map[string]string{
		"paperWidth": width, "paperHeight": height,
		"marginTop": "0.6", "marginBottom": "0.6", "marginLeft": "0.4", "marginRight": "0.4",
		"printBackground": "true", "preferCssPageSize": "false",
	}
	files := []formFile{{"index.html", p.Index}, {"header.html", p.Header}, {"footer.html", p.Footer}}
	for _, set := range []map[string][]byte{p.Styles, p.Images} {
		for _, name := range slices.Sorted(maps.Keys(set)) {
			files = append(files, formFile{name, set[name]})
		}
	}
	return g.post(ctx, "/forms/chromium/convert/html", fields, files)
}

// Merge joins PDFs; the renderer orders them by file name.
func (g *Gotenberg) Merge(ctx context.Context, pdfs [][]byte) ([]byte, error) {
	files := make([]formFile, len(pdfs))
	for i, pdf := range pdfs {
		files[i] = formFile{fmt.Sprintf("%03d.pdf", i+1), pdf}
	}
	return g.post(ctx, "/forms/pdfengines/merge", nil, files)
}

func (g *Gotenberg) post(ctx context.Context, path string, fields map[string]string, files []formFile) ([]byte, error) {
	body, contentType, err := multipartBody(fields, files)
	if err != nil {
		return nil, fmt.Errorf("gotenberg: form: %w", err)
	}
	bounded, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(bounded, http.MethodPost, g.baseURL+path, body)
	if err != nil {
		return nil, fmt.Errorf("gotenberg: request: %w", err)
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, transportError(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxPDFBytes+1))
	switch {
	case err != nil:
		return nil, transportError(ctx, err)
	case resp.StatusCode >= http.StatusInternalServerError:
		return nil, fmt.Errorf("gotenberg: status %d: %w", resp.StatusCode, printdoc.ErrRendererUnavailable)
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("gotenberg: status %d: %.200s", resp.StatusCode, out)
	case len(out) > maxPDFBytes:
		return nil, errors.New("gotenberg: the pdf is over the size limit")
	}
	return out, nil
}

// transportError tells the caller giving up from the renderer not answering.
func transportError(caller context.Context, err error) error {
	if caller.Err() != nil {
		return fmt.Errorf("gotenberg: %w", err)
	}
	return fmt.Errorf("gotenberg: %w: %w", printdoc.ErrRendererUnavailable, err)
}

func multipartBody(fields map[string]string, files []formFile) (io.Reader, string, error) {
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if err := form.WriteField(name, fields[name]); err != nil {
			return nil, "", fmt.Errorf("field %s: %w", name, err)
		}
	}
	for _, f := range files {
		part, err := form.CreateFormFile("files", f.name)
		if err != nil {
			return nil, "", fmt.Errorf("file %s: %w", f.name, err)
		}
		if _, err := part.Write(f.body); err != nil {
			return nil, "", fmt.Errorf("file %s: %w", f.name, err)
		}
	}
	if err := form.Close(); err != nil {
		return nil, "", fmt.Errorf("close: %w", err)
	}
	return &buf, form.FormDataContentType(), nil
}

// UnconfiguredRenderer is the renderer of a development run with none configured: every call fails as
// unavailable.
type UnconfiguredRenderer struct{}

// Convert fails: there is no renderer.
func (UnconfiguredRenderer) Convert(context.Context, printdoc.Page) ([]byte, error) {
	return nil, printdoc.ErrRendererUnavailable
}

// Merge fails: there is no renderer.
func (UnconfiguredRenderer) Merge(context.Context, [][]byte) ([]byte, error) {
	return nil, printdoc.ErrRendererUnavailable
}
