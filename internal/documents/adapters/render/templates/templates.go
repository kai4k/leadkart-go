// Package templates holds the HTML templates and style sheets of the printed documents.
package templates

import "embed"

// FS is every template and style sheet.
//
//go:embed *.gohtml *.css
var FS embed.FS
