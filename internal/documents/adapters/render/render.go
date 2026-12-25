// Package render turns a document's data into the HTML page a PDF is printed from. A page is self
// contained: whatever it refers to is a file sent with it.
package render

import (
	"bytes"
	"fmt"
	"html/template"
	"io/fs"
	"maps"

	"github.com/leadkart/leadkart-go/internal/documents/adapters/render/templates"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
)

// The shipped style sheets.
const (
	portraitSheet  = "a4.css"
	landscapeSheet = "a4-landscape.css"
)

// sheetTemplate is one document template: the file that defines "content" and how it lies.
type sheetTemplate struct {
	file        string
	orientation printdoc.Orientation
}

// documentTemplates lists the shipped document templates by name.
var documentTemplates = map[string]sheetTemplate{
	"purchase-order":     {file: "purchase-order.gohtml"},
	"debit-note":         {file: "debit-note.gohtml"},
	"job-work-challan":   {file: "job-work-challan.gohtml"},
	"deposit-slip":       {file: "deposit-slip.gohtml"},
	"invoice":            {file: "invoice.gohtml"},
	"credit-note":        {file: "credit-note.gohtml"},
	"receipt":            {file: "receipt.gohtml"},
	"packing-slip":       {file: "packing-slip.gohtml"},
	"customer-statement": {file: "customer-statement.gohtml"},
	"report":             {file: "report.gohtml", orientation: printdoc.OrientationLandscape},
}

type parsed struct {
	tmpl        *template.Template
	orientation printdoc.Orientation
}

// Kit holds every template, parsed once.
type Kit struct {
	pages  map[string]parsed
	styles map[string][]byte
}

// New parses the shipped templates.
func New() (*Kit, error) { return newKit(templates.FS, documentTemplates) }

// newKit parses the shared layout and partials of the shipped templates, then each document template
// of table, read from files, on its own copy of them.
func newKit(files fs.FS, table map[string]sheetTemplate) (*Kit, error) {
	shared, err := template.New("kit").Funcs(funcs()).
		ParseFS(templates.FS, "base.gohtml", "header.gohtml", "footer.gohtml", "partials.gohtml")
	if err != nil {
		return nil, fmt.Errorf("render: parse layout: %w", err)
	}
	kit := &Kit{pages: make(map[string]parsed, len(table)), styles: map[string][]byte{}}
	for name, sheet := range table {
		own, err := shared.Clone()
		if err != nil {
			return nil, fmt.Errorf("render: clone layout: %w", err)
		}
		if _, err := own.ParseFS(files, sheet.file); err != nil {
			return nil, fmt.Errorf("render: parse %s: %w", name, err)
		}
		kit.pages[name] = parsed{tmpl: own, orientation: sheet.orientation}
	}
	for _, name := range []string{portraitSheet, landscapeSheet} {
		css, err := fs.ReadFile(templates.FS, name)
		if err != nil {
			return nil, fmt.Errorf("render: read %s: %w", name, err)
		}
		kit.styles[name] = css
	}
	return kit, nil
}

// Render renders one copy of the named document.
func (k *Kit) Render(name string, data printdoc.Picturer, copyLabel string) (printdoc.Page, error) {
	document, ok := k.pages[name]
	if !ok {
		return printdoc.Page{}, fmt.Errorf("render: no template %q", name)
	}
	sheet := portraitSheet
	if document.orientation == printdoc.OrientationLandscape {
		sheet = landscapeSheet
	}
	root := struct {
		Data       printdoc.Picturer
		CopyLabel  string
		StyleSheet string
	}{data, copyLabel, sheet}

	page := printdoc.Page{Images: data.Pictures(), Styles: maps.Clone(k.styles), Orientation: document.orientation}
	for _, part := range []struct {
		name string
		into *[]byte
	}{{"base", &page.Index}, {"header", &page.Header}, {"footer", &page.Footer}} {
		var out bytes.Buffer
		if err := document.tmpl.ExecuteTemplate(&out, part.name, root); err != nil {
			return printdoc.Page{}, fmt.Errorf("render: %s of %s: %w", part.name, name, err)
		}
		*part.into = out.Bytes()
	}
	return page, nil
}
