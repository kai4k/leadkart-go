// Package render turns a document's data into the self-contained HTML page a browser prints.
package render

import (
	"bytes"
	"fmt"
	"html/template"
	"io/fs"

	"github.com/leadkart/leadkart-go/internal/documents/adapters/render/templates"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
)

// documentTemplates lists the shipped document templates by name; each file defines "content".
var documentTemplates = map[string]string{ //nolint:gosec // G101: template file names, not credentials
	"purchase-order":     "purchase-order.gohtml",
	"debit-note":         "debit-note.gohtml",
	"job-work-challan":   "job-work-challan.gohtml",
	"deposit-slip":       "deposit-slip.gohtml",
	"invoice":            "invoice.gohtml",
	"credit-note":        "credit-note.gohtml",
	"receipt":            "receipt.gohtml",
	"packing-slip":       "packing-slip.gohtml",
	"customer-statement": "customer-statement.gohtml",
}

// Kit holds every template, parsed once.
type Kit struct {
	pages map[string]*template.Template
	style template.CSS
}

// New parses the shipped templates.
func New() (*Kit, error) { return newKit(templates.FS, documentTemplates) }

// newKit parses the shared layout and partials of the shipped templates, then each document template
// of table, read from files, on its own copy of them.
func newKit(files fs.FS, table map[string]string) (*Kit, error) {
	shared, err := template.New("kit").Funcs(funcs()).ParseFS(templates.FS, "base.gohtml", "partials.gohtml")
	if err != nil {
		return nil, fmt.Errorf("render: parse layout: %w", err)
	}
	css, err := fs.ReadFile(templates.FS, "a4.css")
	if err != nil {
		return nil, fmt.Errorf("render: read style: %w", err)
	}
	kit := &Kit{pages: make(map[string]*template.Template, len(table)), style: template.CSS(css)} //nolint:gosec // a shipped style sheet
	for name, file := range table {
		own, err := shared.Clone()
		if err != nil {
			return nil, fmt.Errorf("render: clone layout: %w", err)
		}
		if _, err := own.ParseFS(files, file); err != nil {
			return nil, fmt.Errorf("render: parse %s: %w", name, err)
		}
		kit.pages[name] = own
	}
	return kit, nil
}

// Render renders the named document, one copy for each label (one unlabelled copy when there is none).
func (k *Kit) Render(name string, data printdoc.Picturer, labels []string) ([]byte, error) {
	document, ok := k.pages[name]
	if !ok {
		return nil, fmt.Errorf("render: no template %q", name)
	}
	if len(labels) == 0 {
		labels = []string{""}
	}
	type sheet struct {
		Data      printdoc.Picturer
		CopyLabel string
	}
	root := struct {
		Data   printdoc.Picturer
		Style  template.CSS
		Copies []sheet
	}{Data: data, Style: k.style}
	for _, label := range labels {
		root.Copies = append(root.Copies, sheet{data, label})
	}
	var out bytes.Buffer
	if err := document.ExecuteTemplate(&out, "base", root); err != nil {
		return nil, fmt.Errorf("render: %s: %w", name, err)
	}
	page := out.Bytes()
	// Text of the data is escaped, so only the templates' own tags match.
	for file, src := range data.Pictures() {
		page = bytes.ReplaceAll(page, []byte(`src="`+file+`"`), []byte(`src="`+src+`"`))
	}
	return page, nil
}
