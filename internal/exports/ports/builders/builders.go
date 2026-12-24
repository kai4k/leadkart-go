// Package builders hands the modules' export builders to the exports app. It is apart from ports so
// that cmd/worker links no route.
package builders

import (
	"context"
	"io"
	"net/url"

	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	exportsapp "github.com/leadkart/leadkart-go/internal/exports/app"
)

// From hands the modules' builders to the exports app, which may not import tablehttp.
func From(builders ...tablehttp.Builder) []exportsapp.Builder {
	out := make([]exportsapp.Builder, 0, len(builders))
	for _, b := range builders {
		out = append(out, exportsapp.Builder{Name: b.Name, Route: b.Route, Permissions: b.Permissions, IfHeld: b.IfHeld,
			Build: func(ctx context.Context, format string, q url.Values, w io.Writer) (exportsapp.Built, error) {
				built, err := b.Build(ctx, tablehttp.Format(format), q, w)
				return exportsapp.Built(built), err
			}})
	}
	return out
}
